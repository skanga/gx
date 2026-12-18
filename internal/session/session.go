// Package session stores the transcript and tool ledger for a single gx conversation.
package session

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	"gx/internal/filelock"
	"gx/internal/model"
	"gx/internal/profile"
	"gx/internal/promptcache"
)

type Operation struct {
	StartedAtMS              int64                     `json:",omitempty"`
	FinishedAtMS             int64                     `json:",omitempty"`
	CheckpointCommand        *checkpointCommandDetails `json:",omitempty"`
	CheckpointFileReview     json.RawMessage           `json:",omitempty"`
	RecoveryAnswered         bool                      `json:",omitempty"`
	ChildSessionID           string                    `json:",omitempty"`
	OpenedRecord             *OpenedRecord             `json:",omitempty"`
	SubagentStarted          bool                      `json:",omitempty"`
	CommandResult            *model.CommandResult      `json:",omitempty"`
	Legacy                   *legacyToolResult         `json:",omitempty"`
	DisplayError             string                    `json:",omitempty"`
	ShellOwner               string                    `json:",omitempty"`
	FullFileView             bool                      `json:",omitempty"`
	Call                     model.Call
	Approval, Status, Result string
	Target, RepeatOf         string
	Edit                     *model.Edit
}

const unfinishedToolResult = "The outcome is uncertain because gx stopped before recording the result. The tool may have partly run. Check its effects before running it again."

// InterruptedBeforeResult identifies synthetic recovery receipts, including
// those written by older gx versions and imported from an unfinished fx turn.
func (op Operation) InterruptedBeforeResult() bool {
	if op.Status != "uncertain" {
		return false
	}
	switch op.Result {
	case unfinishedToolResult, fxUnfinishedToolResult, "Outcome uncertain after interruption. Requires a fresh decision before repeating.":
		return true
	}
	return false
}

// HasShellResult includes failed processes as well as shell results saved by older versions.
func (op Operation) HasShellResult() bool {
	return op.Call.Name == "shell" && (op.Status == "completed" || op.CommandResult != nil)
}

type modelPreference struct {
	Connection string
	ID         string
}

// UpdateTurn preserves the request prefix and step budget across a planned reload.
type UpdateTurn struct {
	Step      uint64
	System    string
	StartNote string
	TeamNote  string
}

type snapshot struct {
	ImportedLastTurnID       string                  `json:",omitempty"` // Snapshot cursor when the previous prompt has been compacted away.
	LegacyIndexedChildren    []string                `json:",omitempty"`
	RecoveredOutputs         *legacyRecoveredOutputs `json:",omitempty"`
	LegacyOmittedFiles       []string                `json:",omitempty"`
	LegacyCleanupFingerprint string                  `json:",omitempty"`
	// A named fx child can exist before its first journal entry.
	FXMissingChildLog bool `json:",omitempty"`
	// A fork made before the first reply has a catalog entry but no copied prompt.
	EmptyLiveFork bool `json:",omitempty"`

	ImportedCheckpointMeta *CheckpointMeta            `json:",omitempty"`
	ImportedUsage          *model.Usage               `json:",omitempty"` // Provider usage recorded outside the retained messages (imports and cache warming).
	ReportPrefix           *UpdateTurn                `json:",omitempty"`
	UpdateTurn             *UpdateTurn                `json:",omitempty"`
	MovedWebArtifacts      map[string]string          `json:",omitempty"`
	ToolIdentities         map[string]MCPToolIdentity `json:",omitempty"`
	ClientPrompt           json.RawMessage            `json:",omitempty"`
	Children               map[string]string          `json:",omitempty"`
	ChildOrder             []string                   `json:",omitempty"`
	ChildWork              *ChildWork                 `json:",omitempty"`
	ChildOutcomes          []childOutcomeChange       `json:",omitempty"`
	ClosedChildren         map[string]string          `json:",omitempty"`
	PendingProgress        *model.TurnSummary         `json:",omitempty"`
	ChildWaitWorkID        string                     `json:",omitempty"` // Work whose first recovery prompt has already been shown.
	RequestRetry           *RequestRetry              `json:",omitempty"`
	AgentProfile           *profile.AgentProfile      `json:",omitempty"`
	// An unanswered task removed during crash recovery still counts as started.
	InterruptedChildWorkID string `json:",omitempty"`
	// Names remain visible to the parent until reused for a new child.
	UserClosedChildren []string `json:",omitempty"`
	// Workspace overrides the origin repository when resumed elsewhere.
	Workspace               string           `json:",omitempty"`
	InteractiveAt           int64            `json:",omitempty"`
	Checkpoints             []Checkpoint     `json:",omitempty"`
	Model                   *modelPreference `json:",omitempty"`
	ActiveAt                int64
	Version                 int
	Repository              string
	Language                string                 `json:",omitempty"`
	Summary                 *displaySummary        `json:",omitempty"`
	PermissionHistory       []savedPermissionState `json:",omitempty"`
	SavedPermissions        *savedPermissionState  `json:"CommandPermissions,omitempty"`
	TurnSeals               []turnSeal             `json:",omitempty"`
	Operations              []Operation
	Messages                []model.Message
	Ultrafast               *bool                `json:",omitempty"`
	FastBinding             string               `json:",omitempty"`
	Fast                    *bool                `json:",omitempty"`
	Effort                  string               `json:",omitempty"`
	Title                   string               `json:",omitempty"`
	Interrupted             bool                 `json:",omitempty"`
	SuspendedSystem         *string              `json:",omitempty"`
	ChildTasks              []ChildTask          `json:",omitempty"`
	ChildReports            []string             `json:",omitempty"`
	PendingFollowUps        []FollowUp           `json:",omitempty"`
	PendingPrompts          []model.Message      `json:",omitempty"`
	PendingHostSteers       []HostSteer          `json:",omitempty"`
	PendingEditorInputs     []string             `json:",omitempty"`
	PendingRuleNotes        []model.BoundaryNote `json:",omitempty"`
	PendingApprovalFeedback []model.Message      `json:",omitempty"`
	DeferredFeedback        []model.Message      `json:",omitempty"`
	PendingSteering         []model.Message      `json:",omitempty"`
	TurnYielded             bool                 `json:",omitempty"`
	// The editor has reopened an abandoned turn. It is visible in history
	// while the original session can still continue its pending request.
	EditorRecovered bool           `json:",omitempty"`
	TurnRunning     bool           `json:",omitempty"`
	TurnCrashes     uint8          `json:",omitempty"`
	RestoredDraft   *RestoredDraft `json:",omitempty"`
}

func (s snapshot) workspace() string {
	if s.Workspace != "" {
		return s.Workspace
	}
	return s.Repository
}

// NewEphemeral keeps a no-save request entirely in memory.
func NewEphemeral(repo string) *Session {
	return &Session{memory: true, pending: make(map[string]bool), state: snapshot{Version: 1, Repository: repo}}
}

// NewMemorySession assigns a session ID for host protocol requests. The host
// can persist its conversation by exporting checkpoints.
func NewMemorySession(repo string) (*Session, error) {
	id, err := newSessionID()
	if err != nil {
		return nil, err
	}
	s := NewEphemeral(repo)
	s.id = id
	return s, nil
}

type Session struct {
	shellJobsChecked   bool // Only for this open session.
	editor             bool
	conversionNotices  []string // Only for the open that converted this family.
	titleCancel        context.CancelFunc
	titleDone          <-chan struct{}
	closing            bool
	titleGeneration    TitleGeneration     // Last attempt during this open session.
	memoryChildren     map[string]*Session // Child histories that have no disk snapshot.
	imageWindow        ImageWindow
	PromptCache        promptcache.Warmer
	captureMaintenance *captureJob
	forkCapture        *captureJob
	webArtifactBytes   int
	webArtifactCount   int
	nestedWorkChecked  bool
	childDepth         int
	transcriptRevision uint64
	launchEffort       string // Applies to this open conversation only.
	firstSave          chan struct{}
	undo               *undoHistory
	steeringQueued     chan struct{}
	childTurnStarted   chan struct{}
	cancelRequest      context.CancelCauseFunc
	liveLease          *os.File
	live               liveRecord
	memory             bool
	mu                 sync.Mutex
	id, path           string
	canonicalProfile   string
	tempReplays        string
	lock               *os.File
	state              snapshot
	pending            map[string]bool
	replaying          map[string]bool // Scoped to a host-selected recovery batch.

	requestedCompaction string // Model named by an idle /compact in this open session.
}

func location(root, repo string) (string, string, error) {
	abs, err := filepath.Abs(repo)
	if err != nil {
		return "", "", err
	}
	repo, err = filepath.EvalSymlinks(abs)
	if err != nil {
		return "", "", err
	}
	dir, err := sessionDir(root, repo)
	return dir, repo, err
}

// Older Windows journals can contain a DOS short name for the same checkout
// that location now spells with its long name. Compare the directory identity
// only for alternative spellings on the same Windows volume.
func sameWorkspace(a, b string) bool {
	if a == b {
		return true
	}
	if a != filepath.Clean(a) || b != filepath.Clean(b) {
		return false
	}
	if !filepath.IsAbs(a) || !filepath.IsAbs(b) || !strings.EqualFold(filepath.VolumeName(a), filepath.VolumeName(b)) {
		return false
	}
	if runtime.GOOS == "windows" && !strings.ContainsAny(a+b, "~") && !strings.EqualFold(a, b) {
		return false
	}
	left, err := os.Stat(a)
	if err != nil || !left.IsDir() {
		return false
	}
	right, err := os.Stat(b)
	return err == nil && os.SameFile(left, right)
}

func sessionDir(root, repo string) (string, error) {
	catalog, err := sessionCatalogDir(root)
	if err != nil {
		return "", err
	}
	dir := filepath.Join(catalog, repositoryKey(repo))
	return dir, checkStoreDirectory(dir)
}

// CheckStorage opens no session. Commands check the store before interpreting a session ID.
func CheckStorage(root string) error {
	_, err := sessionCatalogDir(root)
	return err
}

func sessionCatalogDir(root string) (string, error) {
	root, err := profileDir(root)
	if err != nil {
		return "", err
	}
	dir := filepath.Join(root, "sessions")
	return dir, checkStoreDirectory(dir)
}

func checkStoreDirectory(path string) error {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return ErrUnsafeRecoveryPath
	}
	return nil
}

func profileDir(root string) (string, error) {
	if root == "" {
		root = os.Getenv("GX_HOME")
	}
	if root == "" {
		cfg, err := os.UserConfigDir()
		if err != nil {
			return "", err
		}
		root = filepath.Join(cfg, "gx")
	}
	root, err := filepath.Abs(root)
	if err != nil {
		return "", err
	}
	parent := filepath.Dir(root)
	if info, err := os.Lstat(parent); err == nil && info.Mode()&os.ModeSymlink != 0 {
		return "", ErrInvalidSessionFormat
	}
	// macOS commonly spells the temporary directory through /var. Resolve
	// ancestors shared with the OS while keeping the profile and its direct
	// parent subject to the existing no-follow checks.
	if grand := filepath.Dir(parent); grand != parent {
		if resolved, err := filepath.EvalSymlinks(grand); err == nil {
			root = filepath.Join(resolved, filepath.Base(parent), filepath.Base(root))
		} else if !errors.Is(err, os.ErrNotExist) {
			return "", err
		}
	}
	return root, checkStoreDirectory(root)
}

func repositoryKey(repo string) string {
	hash := sha256.Sum256([]byte(repo))
	return hex.EncodeToString(hash[:])
}

// Make each new directory entry durable, including the first session in a
// previously unused storage root. Concurrent creators may reach Mkdir together.
func ensureDir(path string) error {
	info, err := os.Stat(path)
	if err == nil {
		if !info.IsDir() {
			return fmt.Errorf("%s is not a directory", path)
		}
		return nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	parent := filepath.Dir(path)
	if err := ensureDir(parent); err != nil {
		return err
	}
	if err := os.Mkdir(path, 0700); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	return filelock.SyncDir(parent)
}

func validID(id string) bool {
	// Legacy sessions can have literal names, including "last". Keep names
	// distinct from storage suffixes, the journal directory and workspace buckets.
	return filepath.IsLocal(id) && legacySessionName.MatchString(id) && !strings.EqualFold(id, "v2") && !isWorkspaceBucket(id)
}

// List orders sessions for this repository by the most recent saved activity.
func List(root, repo string) ([]string, error) {
	dir, repo, err := location(root, repo)
	if err != nil {
		return nil, err
	}
	dirs, err := catalogDirs(dir)
	if err != nil {
		return nil, err
	}
	type entry struct {
		id       string
		modified time.Time
	}
	var found []entry
	for _, bucket := range dirs {
		entries, err := os.ReadDir(bucket)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		for _, file := range entries {
			id, ok := strings.CutSuffix(file.Name(), ".json")
			if !ok || !validID(id) || !file.Type().IsRegular() {
				continue
			}
			info, err := file.Info()
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			if err != nil {
				return nil, err
			}
			when, err := activity(filepath.Join(bucket, file.Name()), info.ModTime(), repo, bucket == dir)
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			if err != nil {
				return nil, err
			}
			if !when.IsZero() {
				found = append(found, entry{id, when})
			}
		}
	}
	sort.SliceStable(found, func(i, j int) bool { return found[i].modified.After(found[j].modified) })
	var ids []string
	for _, x := range found {
		ids = append(ids, x.id)
	}
	return ids, nil
}

func Open(root, repo string, resumeLast bool) (*Session, error) {
	if resumeLast {
		latest, err := LatestSummary(root, repo)
		if err != nil {
			return nil, err
		}
		return OpenWorkspaceID(root, repo, latest.ID)
	}
	dir, canonical, err := location(root, repo)
	if err != nil {
		return nil, err
	}
	return newSessionInDir(dir, canonical)
}

// OpenConversation starts a new interactive conversation even when its store
// is unavailable. The caller surfaces the storage error alongside the in-memory session.
func OpenConversation(root, repo string) (*Session, error) {
	s, err := Open(root, repo, false)
	if err != nil {
		return NewEphemeral(repo), err
	}
	return s, nil
}

// A saved workspace is already canonical. Forking or recovering its transcript
// only needs the profile directory, even if the checkout has since been removed.
func newSavedCopy(root, repo string) (*Session, error) {
	if !filepath.IsAbs(repo) {
		return nil, errors.New("invalid saved workspace")
	}
	dir, err := sessionDir(root, repo)
	if err != nil {
		return nil, err
	}
	return newSessionInDir(dir, repo)
}

// Nine bytes encode to twelve URL-safe characters. Reject a leading dash
// so the ID can be passed directly to session commands.
func newSessionID() (string, error) {
	var random [9]byte
	for {
		if _, err := rand.Read(random[:]); err != nil {
			return "", err
		}
		id := base64.RawURLEncoding.EncodeToString(random[:])
		if id[0] != '-' {
			return id, nil
		}
	}
}

func newSessionInDir(dir, repo string) (*Session, error) {
	if err := ensureDir(dir); err != nil {
		return nil, err
	}
	id, err := newSessionID()
	if err != nil {
		return nil, err
	}
	s, err := lockSession(dir, repo, id)
	if err != nil {
		return nil, err
	}
	if _, err := os.Lstat(s.path); !errors.Is(err, os.ErrNotExist) {
		s.Close()
		if err != nil {
			return nil, err
		}
		return nil, errors.New("session ID already exists")
	}
	return s, nil
}

func OpenID(root, repo, target string) (*Session, error) {
	if filepath.IsAbs(target) {
		id, err := IDFromFolder(root, target)
		if err != nil {
			return nil, err
		}
		target = id
	}
	return OpenStoredID(root, repo, target)
}

// OpenStoredID reopens a profile session in repo, rebinding it under the writer lock.
func OpenStoredID(root, repo, id string) (*Session, error) {
	return open(root, repo, id, true)
}

// OpenWorkspaceID resolves a workspace-scoped continuation under the writer lock.
func OpenWorkspaceID(root, repo, id string) (*Session, error) {
	return open(root, repo, id, false)
}

var ErrInvalidSessionID = errors.New("invalid session id")
var ErrChildSession = errors.New("Subagent child sessions cannot be resumed directly")

func open(root, repo, id string, rebind bool) (*Session, error) {
	if !validID(id) {
		// A syntactically valid lookup may name an absent session.
		if sessionIDPattern.MatchString(id) && id != "." && id != ".." {
			return nil, fmt.Errorf("session %s: %w", id, os.ErrNotExist)
		}
		return nil, ErrInvalidSessionID
	}
	_, repo, err := location(root, repo)
	if err != nil {
		return nil, err
	}
	f, err := openSnapshot(root, repo, id)
	if errors.Is(err, os.ErrNotExist) {
		return openLegacyConversation(root, repo, id, rebind)
	}
	if err != nil {
		return nil, err
	}
	dir := filepath.Dir(f.Name())
	f.Close()
	s, err := lockSession(dir, repo, id)
	if err != nil {
		return nil, err
	}
	if err := s.load(repo, rebind); err != nil {
		s.Close()
		return nil, err
	}
	if _, err := s.filesDir(s.id); err != nil {
		s.Close()
		return nil, err
	}
	return s, nil
}

func lockSession(dir, repo, id string) (*Session, error) {
	// Pin the spelling of the profile's ancestor when opening the session.
	// macOS temporary paths commonly begin with /var, a link to /private/var.
	// Leave the profile, sessions directory and bucket under no-follow checks.
	abs, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	catalog := filepath.Dir(abs)
	profile := filepath.Dir(catalog)
	parent, err := filepath.EvalSymlinks(filepath.Dir(profile))
	if err != nil {
		return nil, err
	}
	canonicalProfile := filepath.Join(parent, filepath.Base(profile))
	lock, err := filelock.Try(filepath.Join(dir, id+".lock"))
	if err != nil {
		return nil, fmt.Errorf("lock session %s: %w", id, err)
	}
	return &Session{path: filepath.Join(dir, id+".json"), canonicalProfile: canonicalProfile, id: id, lock: lock, pending: make(map[string]bool), state: snapshot{Version: 1, Repository: repo}}, nil
}

// Close the reader before recovery can replace the snapshot. On Windows an
// open reader can prevent the rename that records a move or interrupted turn.
func (s *Session) readForResume() (snapshot, error) {
	f, err := openSnapshotFile(s.path)
	if err != nil {
		return snapshot{}, err
	}
	defer f.Close()
	saved, err := readStoredSnapshot(f, s.id)
	if err != nil {
		return snapshot{}, err
	}
	if saved.ActiveAt == 0 && len(saved.Messages)+len(saved.Operations) > 0 {
		info, err := f.Stat()
		if err != nil {
			return snapshot{}, err
		}
		saved.ActiveAt = info.ModTime().UnixNano()
	}
	return saved, nil
}

func (s *Session) load(repo string, rebind bool) error {
	saved, err := s.readForResume()
	if err != nil {
		return err
	}
	moved := !sameWorkspace(repo, saved.workspace())
	if !rebind && moved {
		return os.ErrNotExist
	}
	if saved.InteractiveAt == 0 && moved {
		// Older gx versions only recorded one interactive ID per workspace.
		id, worked, _ := legacyContinuation(filepath.Dir(filepath.Dir(filepath.Dir(s.path))), saved.workspace())
		if id == s.id {
			saved.InteractiveAt = worked
		}
	}
	if repo == saved.Repository {
		saved.Workspace = ""
	} else {
		saved.Workspace = repo
	}
	s.state = saved
	return s.recover(moved)
}

// RecoverPending reconciles a tool batch interrupted in the current process.
func (s *Session) RecoverPending() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.memory && s.lock == nil {
		return os.ErrClosed
	}
	if len(s.pending) == 0 {
		return nil
	}
	if err := s.recover(false); err != nil {
		return err
	}
	clear(s.pending)
	return nil
}

// Recover pending tool calls as results so providers receive a complete turn.
// A call with a durable start may already have had a side effect.
func (s *Session) recover(moved bool) error {
	next := s.state
	next.Operations = slices.Clone(next.Operations)
	next.Messages = slices.Clone(next.Messages)
	pending := map[string]int{}
	results := map[string]bool{}
	for i, op := range next.Operations {
		if op.Status == "started" {
			pending[op.Call.ID] = i
		}
	}
	for _, m := range next.Messages {
		if m.Role == "tool" {
			results[m.ToolCallID] = true
		}
	}
	changed := false
	resolve := func(call model.Call) {
		if results[call.ID] {
			return
		}
		op := Operation{Call: call, Status: "cancelled", Result: "Interrupted before execution."}
		if call.ArgumentError != "" {
			op.Status, op.Result = "error", call.ArgumentError
		}
		if i, ok := pending[call.ID]; ok {
			op = next.Operations[i]
			op.Status = "uncertain"
			op.Result = unfinishedToolResult
			next.Operations[i] = op
		} else {
			next.Operations = append(next.Operations, op)
		}
		next.insertRecoveryReceipt(model.Message{Role: "tool", ToolCallID: call.ID, ToolFailed: true, Content: op.Result})
		results[call.ID] = true
		changed = true
	}
	for _, m := range s.state.Messages {
		if m.Role == "assistant" {
			for _, call := range m.Calls {
				resolve(call)
			}
		}
	}
	for _, op := range s.state.Operations {
		if op.Status == "started" {
			resolve(op.Call)
		}
	}
	if len(next.PendingRuleNotes) > 0 && (len(next.Messages) == 0 || next.Messages[len(next.Messages)-1].Role != "tool") {
		return ErrInvalidSessionFormat
	}
	if len(next.PendingApprovalFeedback) > 0 || len(next.PendingRuleNotes) > 0 {
		next.finishToolBatch()
		changed = true
	}
	if changed || moved {
		return s.saveMetadata(next)
	}
	return nil
}

func (s *Session) save(next snapshot) error {
	return s.saveAt(next, time.Now().UnixNano())
}

// A setting, workspace move or crash repair preserves the last turn time.
// For a new session (for example, one saved by /rename), use creation time.
func (s *Session) saveMetadata(next snapshot) error {
	if next.ActiveAt == 0 {
		return s.save(next)
	}
	return s.saveAt(next, next.ActiveAt)
}

// SaveError reports an error writing a session snapshot, retaining its filesystem cause.
type SaveError struct{ Cause error }

func (e *SaveError) Unwrap() error { return e.Cause }
func (e *SaveError) Error() string {
	if reason := storageFault(e.Cause); reason != "" {
		return "Session could not be saved: " + reason
	}
	return "Session could not be saved: " + e.Cause.Error()
}

// LoadError identifies a failure opening saved session data, independently
// of any later failure selecting its model or configuring its workspace.
type LoadError struct{ Cause error }

func (e *LoadError) Unwrap() error { return e.Cause }
func (e *LoadError) Error() string {
	const prefix = "Session could not be loaded"
	var problem legacyFormatError
	if errors.As(e.Cause, &problem) {
		return prefix + " (InvalidSessionFormat): " + problem.Error()
	}
	if reason := storageFault(e.Cause); reason != "" {
		return prefix + ": " + reason
	}
	return prefix
}

func storageFault(err error) string {
	switch {
	case errors.Is(err, os.ErrPermission):
		return "permission denied"
	case errors.Is(err, syscall.EROFS):
		return "the disk is read-only"
	case errors.Is(err, syscall.ENOSPC):
		return "the disk is full"
	case errors.Is(err, syscall.EFBIG):
		return "a file-size limit was reached"
	}
	return ""
}

func (s *Session) saveAt(next snapshot, activity int64) error {
	return s.saveWithSummary(next, activity, nil)
}

func (s *Session) saveWithSummary(next snapshot, activity int64, imported *displaySummary) (saveErr error) {
	defer func() {
		if saveErr != nil {
			saveErr = &SaveError{Cause: saveErr}
		}
	}()
	if !s.memory && s.lock == nil {
		return os.ErrClosed
	}
	previousActivity := next.ActiveAt
	next.ActiveAt = activity
	created := next.ActiveAt
	if previousActivity != 0 {
		created = previousActivity
	}
	if next.Summary != nil {
		created = next.Summary.Created * int64(time.Millisecond)
	}
	if !next.hasPendingForegroundWork() {
		next.ReportPrefix = nil
	}
	if next.SuspendedSystem == nil {
		next.UpdateTurn = nil
		next.PendingProgress = nil
	}
	if s.imageWindow.Images > 0 && next.SuspendedSystem == nil && (s.state.SuspendedSystem != nil || len(next.Messages) > len(s.state.Messages)) {
		if err := s.commitImageWindow(&next); err != nil {
			return err
		}
	}
	previousSeals := len(next.TurnSeals)
	next.sealFinishedTurns()
	if len(next.TurnSeals) > 0 {
		next.EmptyLiveFork = false
	}
	if s.state.TurnRunning && len(next.TurnSeals) > previousSeals {
		if s.editor {
			next.TurnSeals[previousSeals].EditorContinuations = s.state.TurnCrashes
		}
		// Publish a language change only when its prompt enters the transcript.
		end := next.TurnSeals[len(next.TurnSeals)-1].End
		for i := end - 1; i >= 0; i-- {
			if m := next.Messages[i]; m.Role == "user" {
				if tag := promptLanguage(m.Content); tag != "" {
					next.Language = tag
				}
				break
			}
		}
	}
	next.Language = next.conversationLanguage()
	if imported != nil {
		next.Summary = imported
	} else {
		next.Summary = summarize(next, time.Unix(0, created).UnixMilli())
	}
	if s.memory {
		s.transcriptRevision++
		s.state = next
		return nil
	}
	if s.state.ActiveAt == 0 {
		if _, err := s.filesDir(s.id); err != nil {
			return err
		}
	}
	dir := filepath.Dir(s.path)
	f, err := os.CreateTemp(dir, ".saving-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if err = json.NewEncoder(f).Encode(next); err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	if err = replaceSnapshot(f.Name(), s.path); err != nil {
		return err
	}
	s.transcriptRevision++
	s.state = next
	if s.firstSave != nil {
		close(s.firstSave)
		s.firstSave = nil
	}
	return filelock.SyncDir(dir)
}

// SavedConnection identifies the endpoint that owns the session's model choice.
func (s *Session) SavedConnection() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.state.Model != nil {
		return s.state.Model.Connection
	}
	// Older sessions started with an explicit model sometimes recorded the
	// connection only on the provider's completed request.
	for i := len(s.state.Messages) - 1; i >= 0; i-- {
		if last := s.state.Messages[i].RequestEstimate; last != nil && last.Connection != "" {
			return last.Connection
		}
	}
	return ""
}

// SavedModel returns the user's choice for this provider connection.
func (s *Session) SavedModel(connection string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	legacy, _, _ := strings.Cut(connection, ":v1:")
	protocol, _, _ := strings.Cut(connection, ":")
	if m := s.state.Model; m != nil && (m.Connection == connection || m.Connection == legacy || m.Connection == protocol) {
		return m.ID
	}
	// Older sessions recorded the launch model on requests only.
	if s.state.Model == nil || strings.HasPrefix(connection, "gateway:") {
		for i := len(s.state.Messages) - 1; i >= 0; i-- {
			last := s.state.Messages[i].RequestEstimate
			if last != nil && (last.Connection == connection || last.Connection == legacy) && last.Model != "" {
				return last.Model
			}
		}
	}
	return ""
}

func (s *Session) SetModel(connection, id string) error {
	return s.SetModelOptions(connection, id, "", nil, "")
}

// SetModelOptions commits a picker choice in one session snapshot.
func (s *Session) SetModelOptions(connection, id, effort string, fast *bool, binding string) error {
	return s.SetModelSpeed(connection, id, effort, fast, nil, binding)
}

func (s *Session) SetModelSpeed(connection, id, effort string, fast, ultra *bool, binding string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.memory && s.lock == nil {
		return os.ErrClosed
	}
	pref := modelPreference{connection, id}
	if old := s.state.Model; old != nil && *old == pref && effort == "" && fast == nil && ultra == nil {
		return nil
	}
	next := s.state
	if next.Ultrafast != nil && (next.Model != nil && *next.Model != pref || fast != nil && *fast) {
		off := false
		next.Ultrafast = &off
	}
	if ultra != nil {
		v := *ultra
		next.Ultrafast = &v
	}
	next.Model = &pref
	if effort != "" {
		next.Effort = effort
	}
	if fast != nil {
		value := *fast
		next.Fast = &value
		next.FastBinding = ""
		if value {
			next.FastBinding = binding
		}
	}
	return s.commitSelection(next, effort != "")
}

// With the session locked, save a selection before retiring its launch override.
func (s *Session) commitSelection(next snapshot, selectedEffort bool) error {
	s.PromptCache.Stop()
	if next.ActiveAt == 0 {
		s.state = next
	} else if err := s.saveMetadata(next); err != nil {
		return err
	}
	if selectedEffort {
		s.launchEffort = ""
	}
	return nil
}

func (s *Session) UltrafastMode(override *bool) bool {
	if override != nil {
		return *override
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.state.Ultrafast != nil && *s.state.Ultrafast
}

// InitializeSpeed snapshots profile defaults without replacing saved session choices.
func (s *Session) InitializeSpeed(fast bool, binding string, ultra bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.memory && s.lock == nil {
		return os.ErrClosed
	}
	next := s.state
	if next.Fast != nil && next.Ultrafast != nil {
		return nil
	}
	if next.Ultrafast == nil {
		next.Ultrafast = &ultra
	}
	if next.Fast == nil {
		next.Fast = &fast
		if fast {
			next.FastBinding = binding
		}
	}
	if next.ActiveAt == 0 {
		s.state = next
		return nil
	}
	return s.saveMetadata(next)
}

func (s *Session) SetUltrafast(enabled bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.memory && s.lock == nil {
		return os.ErrClosed
	}
	if saved := s.state.Ultrafast; saved != nil && *saved == enabled && !(enabled && s.state.Fast != nil && *s.state.Fast) {
		return nil
	}
	next := s.state
	next.Ultrafast = &enabled
	if enabled {
		off := false
		next.Fast = &off
		next.FastBinding = ""
	}
	if next.ActiveAt == 0 {
		s.state = next
		return nil
	}
	return s.saveMetadata(next)
}

func (s *Session) FastMode(override *bool, fallback bool) bool {
	if override != nil {
		return *override
	}
	if saved, _ := s.FastPreference(); saved != nil {
		return *saved
	}
	return fallback
}

// FastPreference returns the immutable session override, if one was saved.
func (s *Session) FastPreference() (*bool, string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.state.Fast == nil {
		return nil, ""
	}
	value := *s.state.Fast
	return &value, s.state.FastBinding
}

func (s *Session) SetFast(enabled bool, binding string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.memory && s.lock == nil {
		return os.ErrClosed
	}
	if !enabled {
		binding = ""
	}
	if s.state.Fast != nil && *s.state.Fast == enabled && binding == s.state.FastBinding && !(enabled && s.state.Ultrafast != nil && *s.state.Ultrafast) {
		return nil
	}
	next := s.state
	if enabled {
		off := false
		next.Ultrafast = &off
	}
	next.FastBinding = binding
	next.Fast = &enabled
	if next.ActiveAt == 0 {
		s.state = next
		return nil
	}
	return s.saveMetadata(next)
}

// Named agent settings are fixed at launch. Forks and resumes inherit that copy.
func (s *Session) AgentProfile() profile.AgentProfile {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.state.AgentProfile == nil {
		return profile.AgentProfile{Name: "main"}
	}
	return *s.state.AgentProfile
}

func (s *Session) SetAgentProfile(p profile.AgentProfile) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	next := s.state
	if (p.Name == "main" || p.Name == "") && s.childDepth == 0 {
		if next.AgentProfile == nil {
			return nil
		}
		next.AgentProfile = nil
	} else {
		next.AgentProfile = &p
	}
	if next.ActiveAt == 0 {
		s.state = next
		return nil
	}
	return s.saveMetadata(next)
}

func (s *Session) ReasoningEffort() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.launchEffort != "" {
		return s.launchEffort
	}
	return s.state.Effort
}

func (s *Session) SavedEffort() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.state.Effort
}

// SetLaunchEffort applies the parsed CLI option without changing saved preferences.
func (s *Session) SetLaunchEffort(effort string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.launchEffort = effort
}

func (s *Session) SetEffort(raw string) error {
	effort, err := model.ParseEffort(raw)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.memory && s.lock == nil {
		return os.ErrClosed
	}
	if effort == s.state.Effort {
		s.launchEffort = ""
		return nil
	}
	next := s.state
	next.Effort = effort
	return s.commitSelection(next, true)
}

func (s *Session) TurnCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	if summary := s.state.Summary; summary != nil {
		return summary.Turns
	}
	return 0
}

// WhenSaved returns a closed channel for an existing snapshot, or wakes the
// terminal when the first save installs it. Ephemeral sessions never signal.
func (s *Session) WhenSaved() <-chan struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.memory {
		return nil
	}
	if s.firstSave != nil {
		return s.firstSave
	}
	ready := make(chan struct{})
	if info, err := os.Stat(s.path); err == nil && info.Mode().IsRegular() {
		close(ready)
	} else {
		s.firstSave = ready
	}
	return ready
}

// SavedID names the currently resumable snapshot, including an empty fork.
func (s *Session) SavedID() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.memory || s.path == "" {
		return ""
	}
	if info, err := os.Stat(s.path); err == nil && info.Mode().IsRegular() {
		return s.id
	}
	return ""
}

func (s *Session) InOriginalWorkspace(repo string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.state.Repository == repo
}

func (s *Session) TranscriptPath() string { return s.path }

func (s *Session) ID() string { return s.id }

// RecordCacheUsage saves usage from idle pings without adding a conversation message.
func (s *Session) RecordCacheUsage(usage *model.Usage) error {
	if usage == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	next := s.state
	total := new(model.Usage)
	total.Add(next.ImportedUsage)
	total.Add(usage)
	next.ImportedUsage = total
	return s.saveMetadata(next)
}

func (s *Session) Close() error {
	s.mu.Lock()
	s.closing = true
	cancel, done := s.titleCancel, s.titleDone
	s.mu.Unlock()
	if cancel != nil {
		cancel()
		<-done
	}
	s.PromptCache.Close()
	s.mu.Lock()
	defer s.mu.Unlock()
	s.captureMaintenance.finish()
	s.forkCapture.finish()
	s.captureMaintenance, s.forkCapture = nil, nil
	if !s.memory && s.lock == nil {
		return nil
	}
	if s.memory {
		s.memory = false
		if s.tempReplays != "" {
			return os.RemoveAll(s.tempReplays)
		}
		return nil
	}
	var liveErr error
	if s.liveLease != nil {
		liveErr = errors.Join(os.Remove(s.path+".live"), s.liveLease.Close(), os.Remove(s.liveLease.Name()))
		s.liveLease = nil
	}
	err := errors.Join(liveErr, s.lock.Close())
	s.lock = nil
	return err
}
func (s *Session) Messages() []model.Message {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.cloneMessages()
}
func (s *Session) cloneMessages() []model.Message {
	messages := slices.Clone(s.state.Messages)
	for i := range messages {
		messages[i] = messages[i].Clone()
	}
	return messages
}
func (s *Session) HasServedModel(requested, served string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.ContainsFunc(s.state.Messages, func(m model.Message) bool { return m.ServedModel == served && m.RequestedModel == requested })
}

// CommandResult returns process metadata for the most recent matching tool call.
func (s *Session) CommandResult(id string) *model.CommandResult {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := len(s.state.Operations) - 1; i >= 0; i-- {
		if op := s.state.Operations[i]; op.Call.ID == id {
			return op.CommandResult
		}
	}
	return nil
}

// SubagentStarted reports the saved outcome of a completed message call.
func (s *Session) SubagentStarted(id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := len(s.state.Operations) - 1; i >= 0; i-- {
		if op := s.state.Operations[i]; op.Call.ID == id {
			return op.SubagentStarted
		}
	}
	return false
}

func (s *Session) Operations() []Operation {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.cloneOperations()
}
func (s *Session) cloneOperations() []Operation {
	ops := slices.Clone(s.state.Operations)
	for i := range ops {
		ops[i].CheckpointFileReview = slices.Clone(ops[i].CheckpointFileReview)
		if ops[i].OpenedRecord != nil {
			r := *ops[i].OpenedRecord
			ops[i].OpenedRecord = &r
		}
		if ops[i].Edit != nil {
			edit := *ops[i].Edit
			ops[i].Edit = &edit
		}
	}
	return ops
}

// TranscriptSince returns a consistent snapshot only when the displayed session has changed.
func (s *Session) TranscriptSince(prior uint64) (uint64, []model.Message, []Operation) {
	s.mu.Lock()
	defer s.mu.Unlock()
	revision := s.transcriptRevision + 1
	if revision == prior {
		return revision, nil, nil
	}
	messages := s.cloneMessages()
	s.state.markTranscriptInterruptions(messages)
	return revision, messages, s.cloneOperations()
}

// BeginTurn saves the recovery record with the prompt before the agent can send it.
func (s *Session) BeginTurn(m model.Message, system string, interactive bool) error {
	if m.Role != "user" {
		return errors.New("turn must start with a user message")
	}
	return s.appendMessage(m, &system, interactive, appendRegular, "")
}

// BeginFollowUp moves the accepted input into history and records its recovery
// point in the same snapshot, so a restart cannot run it twice.
func (s *Session) BeginFollowUp(m model.Message, system string, interactive bool) error {
	return s.appendMessage(m, &system, interactive, appendFollowUp, "")
}

// BeginQueuedTurn consumes the oldest foreground prompt in the same snapshot
// that records its submission and makes the turn resumable.
func (s *Session) BeginQueuedTurn(m model.Message, system string, interactive bool) error {
	return s.appendMessage(m, &system, interactive, appendQueuedPrompt, "")
}

func (s *Session) Append(m model.Message) error {
	return s.appendMessage(m, nil, false, appendRegular, "")
}

// AppendReply rejects a provider response superseded by live user input.
func (s *Session) AppendReply(m model.Message) error {
	return s.appendMessage(m, nil, false, appendProviderReply, "")
}

// JoinChildReport saves the stalled reply and delivers the queued report in
// the same transaction, so a restart cannot lose or duplicate the handoff.
func (s *Session) JoinChildReport(m model.Message, report string) error {
	m.StandaloneResponse = true
	return s.appendMessage(m, nil, false, appendProviderReply, report)
}

type appendSource uint8

const (
	appendRegular appendSource = iota
	appendProviderReply
	appendQueuedPrompt
	appendFollowUp
)

func setMessageCheckpoint(m *model.Message, checkpoint int) {
	if m.Gateway != nil {
		m.Gateway.Checkpoints = checkpoint
	}
	if m.Chat != nil {
		m.Chat.Checkpoints = checkpoint
	}
	if m.Gemini != nil {
		m.Gemini.Checkpoints = checkpoint
	}
	if m.Anthropic != nil {
		m.Anthropic.Checkpoints = checkpoint
	}
	if m.Codex != nil {
		m.Codex.Checkpoints = checkpoint
	}
	if m.RequestEstimate != nil {
		m.RequestEstimate.Checkpoints = checkpoint
	}
}

func (s *Session) appendMessage(m model.Message, system *string, interactive bool, source appendSource, joinedReport string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if source == appendProviderReply && len(s.state.PendingSteering) > 0 {
		// Parent feedback waits for the next step or the next turn if this reply ends the work.
		if slices.ContainsFunc(s.state.PendingSteering, func(input model.Message) bool { return input.ParentFeedbackID == "" }) {
			return ErrSteered
		}
	}
	if m.Role == "assistant" && len(m.Calls) > 0 {
		// Reject malformed replies before saving them; otherwise a repeated call
		// ID leaves a transcript that cannot be paired with unique tool results.
		used := make(map[string]bool)
		for _, prior := range s.state.Messages {
			for _, call := range prior.Calls {
				used[call.ID] = true
			}
		}
		for _, op := range s.state.Operations {
			used[op.Call.ID] = true
		}
		for _, call := range m.Calls {
			if call.ID == "" || used[call.ID] {
				return fmt.Errorf("missing or repeated tool call ID %q", call.ID)
			}
			used[call.ID] = true
		}
	}
	for _, call := range m.Calls {
		s.pending[call.ID] = true
	}
	m = m.Clone()
	if (m.Role == "user" || m.Role == "steering") && m.SentAtMS == 0 {
		m.SentAtMS = time.Now().UnixMilli()
	}
	setMessageCheckpoint(&m, len(s.state.Checkpoints))
	next := s.state
	if source == appendFollowUp {
		i := slices.IndexFunc(next.PendingFollowUps, func(item FollowUp) bool { return item.ID == m.ClientTurnID })
		if i < 0 {
			return errors.New("follow-up is missing")
		}
		next.PendingFollowUps = append(slices.Clip(next.PendingFollowUps[:i]), next.PendingFollowUps[i+1:]...)
	}
	if source == appendQueuedPrompt {
		if m.Role != "user" || len(next.PendingPrompts) == 0 || m.SentAtMS != next.PendingPrompts[0].SentAtMS {
			return errors.New("queued prompt is missing")
		}
		next.PendingPrompts = slices.Clone(next.PendingPrompts[1:])
	}
	if source == appendProviderReply || m.Role == "assistant" || m.Role == "user" {
		next.RequestRetry = nil
		next.UpdateTurn = nil
	}
	if len(next.PendingSteering) > 0 && m.EndsTurn() {
		next.DeferredFeedback = slices.Clip(next.DeferredFeedback)
		next.Messages = slices.Clip(next.Messages)
		for _, input := range next.PendingSteering {
			if input.ParentFeedbackID != "" {
				next.DeferredFeedback = append(next.DeferredFeedback, input)
			} else {
				next.Messages = append(next.Messages, input)
			}
		}
		next.PendingSteering = nil
	}
	if m.EndsTurn() || m.Role == "user" {
		next.SuspendedSystem = system
		next.TurnYielded = false
		next.TurnRunning = system != nil
		next.TurnCrashes = 0
	}
	if m.Role == "user" {
		next.FXMissingChildLog = false
		if m.ChildWorkID != "" {
			next.InterruptedChildWorkID = ""
		}
		if len(next.DeferredFeedback) > 0 && m.ChildWorkID == next.DeferredFeedback[0].ParentFeedbackID {
			next.DeferredFeedback = nil
		}
		if m.ChildMail {
			next.takeChildReport(m.Content)
		}
		next.PendingProgress = nil
		next.Interrupted = false
		next.EditorRecovered = false
		if s.editor && next.TurnRunning && len(next.TurnSeals) == 0 {
			next.Language = "und"
		} else if tag := promptLanguage(m.Content); tag != "" && (!next.TurnRunning || len(next.TurnSeals) == 0) {
			next.Language = tag
		}
	}
	if interactive {
		next.InteractiveAt = time.Now().UnixNano()
	}
	next.Messages = append(slices.Clip(next.Messages), m)
	if joinedReport != "" {
		if len(next.ChildReports) == 0 || next.ChildReports[0] != joinedReport {
			return errors.New("queued child report is missing")
		}
		next.takeChildReport(joinedReport)
		next.Messages = append(next.Messages, model.Message{Role: "steering", ChildMail: true, Content: joinedReport, SentAtMS: time.Now().UnixMilli()})
	}
	if err := s.save(next); err != nil {
		return err
	}
	if m.Role == "user" && m.ChildWorkID != "" && s.childTurnStarted != nil {
		close(s.childTurnStarted)
		s.childTurnStarted = nil
	}
	return nil
}

func (s *Session) HasPendingTurn() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.state.SuspendedSystem != nil
}

// AmbiguousCalls returns calls from the open turn whose execution started
// without a recorded result. A later assistant step has already consumed
// earlier recovery receipts, so only its most recent batch is eligible.
func (s *Session) AmbiguousCalls() []Operation {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.ambiguousCalls()
}

func (s *Session) ambiguousCalls() []Operation {
	if s.state.SuspendedSystem == nil {
		return nil
	}
	for i := len(s.state.Messages) - 1; i >= 0; i-- {
		m := s.state.Messages[i]
		if m.Role == "user" {
			break
		}
		if m.Role != "assistant" {
			continue
		}
		if len(m.Calls) == 0 {
			break
		}
		ambiguous := make(map[string]Operation)
		for _, op := range s.state.Operations {
			if !op.RecoveryAnswered && op.InterruptedBeforeResult() && (op.Legacy == nil || op.Legacy.RunningAtInterruption) {
				ambiguous[op.Call.ID] = op
			}
		}
		var calls []Operation
		for _, call := range m.Calls {
			if op, ok := ambiguous[call.ID]; ok {
				op.Call = call
				calls = append(calls, op)
			}
		}
		return calls
	}
	return nil
}

// AnswerAmbiguous commits the receipts the host accepts as possibly run.
func (s *Session) AnswerAmbiguous(rerun []string) ([]Operation, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var answered []Operation
	ids := make(map[string]bool)
	for _, op := range s.ambiguousCalls() {
		if !slices.Contains(rerun, op.Call.ID) {
			answered = append(answered, op)
			ids[op.Call.ID] = true
		}
	}
	if len(answered) == 0 {
		return nil, nil
	}
	next := s.state
	next.Operations = slices.Clone(next.Operations)
	for i, op := range next.Operations {
		if ids[op.Call.ID] {
			next.Operations[i].RecoveryAnswered = true
		}
	}
	return answered, s.saveMetadata(next)
}

// ReplayAmbiguous allows the selected recovery receipts to be replaced once,
// in original call order. The old receipt remains durable until Start or Skip.
func (s *Session) ReplayAmbiguous(ids []string, run func([]model.Call) error) error {
	s.mu.Lock()
	selected := make(map[string]bool, len(ids))
	for _, id := range ids {
		selected[id] = true
	}
	var calls []model.Call
	for _, op := range s.ambiguousCalls() {
		if selected[op.Call.ID] {
			calls = append(calls, op.Call)
		}
	}
	if len(calls) != len(ids) || s.replaying != nil {
		s.mu.Unlock()
		return errors.New("rerun requires distinct running calls from the open turn")
	}
	s.replaying = selected
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		s.replaying = nil
		s.mu.Unlock()
	}()
	return run(calls)
}

// ClientTurns identifies the open turn and the most recently closed one for
// a host retrying a prompt after reconnecting. CLI turns can have empty IDs.
func (s *Session) ClientTurns() (openID string, pending bool, lastClosedID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	pending = s.state.SuspendedSystem != nil
	needOpen := pending
	for i := len(s.state.Messages) - 1; i >= 0; i-- {
		m := &s.state.Messages[i]
		if m.Role != "user" {
			continue
		}
		if needOpen {
			openID = m.ClientTurnID
			needOpen = false
			continue
		}
		return openID, pending, m.ClientTurnID
	}
	return openID, pending, s.state.ImportedLastTurnID
}

func (snap *snapshot) stoppedBeforeFinish() bool {
	return snap.SuspendedSystem != nil && snap.UpdateTurn == nil && !snap.TurnYielded
}

func (s *Session) StoppedBeforeFinish() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.state.stoppedBeforeFinish()
}

const resumeNotice = "Resuming from unexpected session interruption."

type PendingTurnClaim struct {
	Interactive, Editor bool
	AfterCutoff         bool // The durable host deliberately stopped the previous worker.
}

// TurnCrashLimit is the crash count at which a recovered turn is interrupted.
const TurnCrashLimit = 3

// ClaimPendingTurn counts an abrupt exit only when a new worker takes over.
// Looking at a transcript or opening the session does not consume a retry.
func (s *Session) ClaimPendingTurn(claim PendingTurnClaim) (system string, stopped bool, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	next := s.state
	if next.SuspendedSystem == nil {
		return "", false, errors.New("no pending turn")
	}
	// Older sessions recorded the open wait without its work ID.
	if next.ChildWaitWorkID == "" && next.RequestRetry != nil && next.RequestRetry.WaitingForChoice() {
		for i := len(next.Messages) - 1; i >= 0; i-- {
			if next.Messages[i].Role == "user" {
				next.ChildWaitWorkID = next.Messages[i].ChildWorkID
				break
			}
		}
	}
	next.EditorRecovered = false
	if next.TurnRunning && !claim.AfterCutoff {
		if next.TurnCrashes >= TurnCrashLimit-1 {
			next.PendingSteering = nil
			next.Interrupted = true
			next.RequestRetry = nil
			next.SuspendedSystem, next.TurnRunning, next.TurnCrashes = nil, false, 0
			return "", true, s.saveMetadata(next)
		}
		next.TurnCrashes++
	}
	if !claim.AfterCutoff && (claim.Editor || claim.Interactive) && next.stoppedBeforeFinish() {
		// A notice is model context within the open turn, including after a second crash.
		seen := false
		for i := len(next.Messages) - 1; i >= 0; i-- {
			m := next.Messages[i]
			if m.Role == "user" {
				break
			}
			if m.Role == model.HookContextRole && m.Content == resumeNotice {
				seen = true
				break
			}
		}
		if !seen {
			next.Messages = append(slices.Clip(next.Messages), model.Message{Role: model.HookContextRole, Content: resumeNotice})
		}
	}
	next.TurnYielded = false
	next.TurnRunning = true
	if claim.Interactive {
		next.InteractiveAt = time.Now().UnixNano()
	}
	return *next.SuspendedSystem, false, s.save(next)
}

func (s *Session) PendingTurnProgress() model.TurnSummary {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.state.PendingProgress == nil {
		return model.TurnSummary{}
	}
	return *s.state.PendingProgress
}

// SaveReportPrefix retains the completed parent's instructions while its workers finish.
func (s *Session) SaveReportPrefix(prefix UpdateTurn) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.state.ReportPrefix != nil && *s.state.ReportPrefix == prefix {
		return nil
	}
	next := s.state
	next.ReportPrefix = &prefix
	return s.saveMetadata(next)
}

func (s *Session) ReportPrefix() *UpdateTurn {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.state.ReportPrefix == nil {
		return nil
	}
	prefix := *s.state.ReportPrefix
	return &prefix
}

func (s *Session) PendingUpdateTurn() (UpdateTurn, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.state.UpdateTurn == nil {
		return UpdateTurn{}, false
	}
	return *s.state.UpdateTurn, true
}

// CheckpointRequest keeps a held turn open to new input until the host exits.
func (s *Session) CheckpointRequest(progress model.TurnSummary, turn UpdateTurn) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	next := s.state
	next.PendingProgress = &progress
	next.UpdateTurn = &turn
	return s.save(next)
}

// YieldRequest records the next step and marks the pause as deliberate.
func (s *Session) YieldRequest(progress model.TurnSummary, turn UpdateTurn) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	next := s.state
	next.PendingProgress, next.UpdateTurn = &progress, &turn
	next.TurnRunning, next.TurnYielded = false, true
	return s.save(next)
}

func (s *Session) SuspendRequest(system string, progress model.TurnSummary) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	next := s.state
	next.TurnRunning = false
	next.PendingProgress = &progress
	next.SuspendedSystem = &system
	return s.save(next)
}

// InterruptedTurn retains the recovery state displaced by a new editor prompt
// until the provider answers. Transcript messages and tool results stay in the session.
type InterruptedTurn struct {
	messages             int
	seals                []turnSeal
	checkpoints          []Checkpoint
	system               *string
	update               *UpdateTurn
	progress             *model.TurnSummary
	retry                *RequestRetry
	running, interrupted bool
	editorRecovered      bool
	yielded              bool
	crashes              uint8
	language             string
}

func (s *Session) InterruptedTurn() *InterruptedTurn {
	s.mu.Lock()
	defer s.mu.Unlock()
	state := &s.state
	if state.SuspendedSystem == nil {
		return nil
	}
	return &InterruptedTurn{
		messages: len(state.Messages), seals: state.TurnSeals, checkpoints: state.Checkpoints,
		system: state.SuspendedSystem, update: state.UpdateTurn, progress: state.PendingProgress, retry: state.RequestRetry,
		editorRecovered: state.EditorRecovered, running: state.TurnRunning, yielded: state.TurnYielded, interrupted: state.Interrupted, crashes: state.TurnCrashes, language: state.Language,
	}
}

// DiscardUnansweredTurn supersedes an open editor prompt only while it is
// still the last message. Completed tool steps and steering stay in history.
func (s *Session) DiscardUnansweredTurn(previous *InterruptedTurn) (bool, error) {
	return s.discardUnansweredTurn(previous, "")
}

// DiscardUnansweredChildTurn retains the work ID so a second crash during
// repair still reports the task as interrupted rather than never delivered.
func (s *Session) DiscardUnansweredChildTurn(workID string) (bool, error) {
	if workID == "" {
		return false, nil
	}
	return s.discardUnansweredTurn(nil, workID)
}

func (s *Session) discardUnansweredTurn(previous *InterruptedTurn, workID string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	next := s.state
	end := len(next.Messages) - 1
	if !next.TurnRunning || end < 0 || next.Messages[end].Role != "user" || len(next.PendingSteering) > 0 {
		return false, nil
	}
	if next.Messages[end].ChildMail {
		return false, nil
	}
	if workID != "" {
		last := next.Messages[end]
		if last.ChildWorkID != workID || last.InterruptedReply != "" || next.UpdateTurn != nil || len(next.DeferredFeedback) > 0 {
			return false, nil
		}
		next.InterruptedChildWorkID = workID
	}
	next.Messages = next.Messages[:end]
	if previous != nil && previous.messages == end {
		// Beginning the replacement sealed the old turn. Remove that provisional
		// seal and restore its checkpoint and retry position in the same write.
		next.TurnSeals = previous.seals
		next.Checkpoints = previous.checkpoints
		next.SuspendedSystem = previous.system
		next.TurnRunning, next.TurnCrashes = previous.running, previous.crashes
		next.EditorRecovered = previous.editorRecovered
		next.TurnYielded = previous.yielded
		next.Interrupted, next.Language = previous.interrupted, previous.language
		next.UpdateTurn = previous.update
		next.PendingProgress, next.RequestRetry = previous.progress, previous.retry
	} else {
		next.trimSeals(end)
		for len(next.Checkpoints) > 0 && !next.Checkpoints[len(next.Checkpoints)-1].existsAt(next, end) {
			next.Checkpoints = next.Checkpoints[:len(next.Checkpoints)-1]
		}
		next.Interrupted = len(next.TurnSeals) > 0 && next.TurnSeals[len(next.TurnSeals)-1].Interrupted
		next.SuspendedSystem, next.TurnRunning, next.TurnCrashes = nil, false, 0
		next.RequestRetry = nil
	}
	return true, s.save(next)
}

// MarkInterrupted closes the current turn for transcript readers while
// preserving its provider messages for session recovery.
func (s *Session) MarkInterrupted(partial string) error {
	return s.InterruptTurn(partial, nil)
}

func (s *Session) InterruptTurn(partial string, summary *model.TurnSummary) error {
	return s.endInterruptedTurn(partial, summary, false)
}

// FailChildTurn preserves unread parent messages for the worker's successor.
func (s *Session) FailChildTurn(partial string, summary *model.TurnSummary) error {
	return s.endInterruptedTurn(partial, summary, true)
}

func (s *Session) endInterruptedTurn(partial string, summary *model.TurnSummary, keepFeedback bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	next := s.state
	next.EditorRecovered = false
	next.RequestRetry = nil
	next.SuspendedSystem, next.TurnRunning, next.TurnCrashes = nil, false, 0
	if (partial != "" || summary != nil) && len(next.Messages) > 0 && (len(next.TurnSeals) == 0 || next.TurnSeals[len(next.TurnSeals)-1].End < len(next.Messages)) {
		next.Messages = slices.Clone(next.Messages)
		last := &next.Messages[len(next.Messages)-1]
		if partial != "" {
			last.InterruptedReply = partial
		}
		if summary != nil {
			v := *summary
			last.TurnSummary = &v
		}
	}
	if keepFeedback {
		next.DeferredFeedback = slices.Clip(next.DeferredFeedback)
		for _, m := range next.PendingSteering {
			if m.ParentFeedbackID != "" {
				next.DeferredFeedback = append(next.DeferredFeedback, m)
			}
		}
	}
	next.PendingSteering = nil
	next.Interrupted = true
	return s.save(next)
}

// Start must succeed before the caller executes the approved operation.
func (s *Session) Start(call model.Call, approval string) error {
	return s.StartAt(call, approval, "", "")
}

// StartAt also records the resolved execution target and a prior operation whose
// uncertain outcome the user explicitly approved repeating.
func (s *Session) StartAt(call model.Call, approval, target, repeatOf string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	next := s.state
	if err := s.recordOperation(&next, Operation{Call: call, Approval: approval, Status: "started", Target: target, RepeatOf: repeatOf}); err != nil {
		return err
	}
	if err := s.save(next); err != nil {
		return err
	}
	delete(s.replaying, call.ID)
	s.pending[call.ID] = true
	return nil
}

// Finish commits the operation outcome, transcript result and any edit together.
func (s *Session) Finish(id, status, result string, edit *model.Edit) error {
	return s.FinishWithUsage(id, status, result, edit, nil)
}

func (s *Session) FinishWithUsage(id, status, result string, edit *model.Edit, usage *model.Usage) error {
	return s.finish(id, status, result, edit, false, nil, "", usage, "", "")
}

// AppendHookContext publishes the batch's notes together without starting a new user turn.
func (s *Session) AppendHookContext(notes []string) error {
	if len(notes) == 0 {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	next := s.state
	next.Messages = slices.Clip(next.Messages)
	for _, note := range notes {
		next.Messages = append(next.Messages, model.Message{Role: model.HookContextRole, Content: note})
	}
	return s.save(next)
}

// FinishRead records whether the complete file fit in the model's result.
func (s *Session) FinishRead(id, status, result string, fullFileView bool, image *model.Image) error {
	return s.finish(id, status, result, nil, fullFileView, image, "", nil, "", "")
}

// FinishWithDiagnostic preserves the model result and its terminal diagnostic together.
func (s *Session) FinishWithDiagnostic(id, status, result, display string, usage *model.Usage) error {
	return s.finish(id, status, result, nil, false, nil, "", usage, display, "")
}

func (s *Session) FinishVision(id, status string, result model.VisionResult) error {
	note := ""
	if result.ProviderUnavailable {
		note = model.VisionOutageNotice
	}
	return s.finish(id, status, result.Content, nil, false, nil, "", result.Usage, result.FailureDetail, note)
}

func (s *Session) finish(id, status, result string, edit *model.Edit, fullFileView bool, image *model.Image, handle string, usage *model.Usage, displayError, contextNote string) error {
	var images []model.Image
	if image != nil {
		images = []model.Image{*image}
	}
	return s.FinishTool(id, status, ToolResultRecord{Text: result, Edit: edit, FullFileView: fullFileView, Images: images, ImageHandle: handle, Usage: usage, DisplayError: displayError, ContextNote: contextNote})
}

// ToolResultRecord records a tool response with its attachments, usage, and context in one transaction.
type ToolResultRecord struct {
	MCPIdentity                                  *MCPToolIdentity // A cold call can discover its wire name during execution.
	ReviewFeedback                               bool
	RuleNotes                                    []model.BoundaryNote
	OpenedRecord                                 *OpenedRecord
	SubagentStarted                              bool
	CommandResult                                *model.CommandResult
	ChildTask                                    *ChildTask
	ChildMail                                    string // Mail delivered by a wait is committed with its tool result.
	Text, DisplayError, ContextNote, ImageHandle string
	FullFileView                                 bool
	Edit                                         *model.Edit
	Images                                       []model.Image
	Usage                                        *model.Usage
}

// ModelOutput carries the replay handle into the conversation after Ctrl-C.
func (r ToolResultRecord) ModelOutput(status string) string {
	if status == "cancelled" {
		return r.cancelledOutput(r.Text)
	}
	return r.Text
}

func (r ToolResultRecord) cancelledOutput(fallback string) string {
	if r.CommandResult != nil && r.CommandResult.OutputFile != nil {
		if handle := *r.CommandResult.OutputFile; IsShellReplay(handle) && shellResultReplay(r.Text) == handle {
			return cancelledCommandReceipt(handle)
		}
	}
	return fallback
}

func (s *Session) FinishTool(id, status string, r ToolResultRecord) error {
	result, handle, images, edit := r.Text, r.ImageHandle, r.Images, r.Edit
	s.mu.Lock()
	defer s.mu.Unlock()
	if status == "" || status == "started" {
		return errors.New("expected a final tool status")
	}
	next := s.state
	for i, op := range next.Operations {
		if op.Call.ID != id {
			continue
		}
		if op.Status != "started" {
			return fmt.Errorf("tool call %s already finished", id)
		}
		if len(images) > 0 && !s.memory {
			// Keep inline bytes as a fallback if the derived image store is unavailable.
			if saved, err := s.storeToolImage(images...); err == nil {
				handle = saved
				images = nil
			}
		}
		if handle != "" {
			result = imageResultNotice(handle) + result
		}
		if r.MCPIdentity != nil {
			op.Call.MCPServer, op.Call.MCPTool, op.Call.MCPTitle = r.MCPIdentity.Server, r.MCPIdentity.Tool, r.MCPIdentity.Title
		}
		op.OpenedRecord = r.OpenedRecord
		op.SubagentStarted = r.SubagentStarted
		if r.ChildTask != nil {
			op.ChildSessionID = r.ChildTask.ChildID
		}
		op.FinishedAtMS = max(op.StartedAtMS, time.Now().UnixMilli())
		op.CommandResult = r.CommandResult
		op.Status, op.Result, op.DisplayError = status, result, r.DisplayError
		if op.Call.Name == "shell" {
			op.ShellOwner = s.id
		}
		op.FullFileView = r.FullFileView
		if edit != nil {
			copy := *edit
			op.Edit = &copy
		}
		next.Operations = slices.Clone(next.Operations)
		next.Operations[i] = op
		msg := model.Message{ContextNote: r.ContextNote, Usage: r.Usage, Role: "tool", ToolCallID: id, Content: op.modelOutput(), ToolFailed: status != "completed", ToolImageHandle: handle}
		msg.Images = images
		if s.replaying != nil {
			next.insertRecoveryReceipt(msg)
		} else {
			next.Messages = append(slices.Clip(next.Messages), msg)
		}
		next.PendingRuleNotes = append(slices.Clip(next.PendingRuleNotes), r.RuleNotes...)
		if r.ChildTask != nil {
			next.ChildTasks = append(slices.Clip(next.ChildTasks), *r.ChildTask)
		}
		if r.ChildMail != "" {
			next.takeChildReport(r.ChildMail)
			next.PendingSteering = append(slices.Clip(next.PendingSteering), model.Message{Role: "steering", ChildMail: true, Content: r.ChildMail, SentAtMS: time.Now().UnixMilli()})
		}
		if len(s.pending) == 1 && s.pending[id] {
			next.finishToolBatch()
		}
		if err := s.save(next); err != nil {
			return err
		}
		if status == "completed" && edit != nil {
			h := s.undoHistory()
			if len(h.edits) == 100 {
				h.edits = slices.Delete(h.edits, 0, 1)
			}
			h.edits = append(h.edits, undoEntry{op.Target, *op.Edit})
		}
		delete(s.pending, id)
		return nil
	}
	return fmt.Errorf("tool call %s was never started", id)
}

// Skip records a tool call that never executed.
func (s *Session) Skip(call model.Call, status, reason string) error {
	return s.SkipWithResult(call, status, ToolResultRecord{Text: reason})
}

const DeferredForInstructions = "Scoped project instructions were added before execution. Review them and reissue this tool call if it is still appropriate."

func (s *Session) DeferForInstructions(call model.Call, notes []model.BoundaryNote) error {
	return s.SkipWithResult(call, "deferred", ToolResultRecord{Text: DeferredForInstructions, RuleNotes: notes})
}

// SkipWithResult persists the decision and its provenance in the same transaction.
func (s *Session) SkipWithResult(call model.Call, status string, result ToolResultRecord) error {
	reason := result.Text
	s.mu.Lock()
	defer s.mu.Unlock()
	if status != "denied" && status != "cancelled" && status != "invalid" && status != "error" && status != "deferred" {
		return fmt.Errorf("invalid skipped tool status %q", status)
	}
	next := s.state
	if err := s.recordOperation(&next, Operation{Call: call, Approval: reason, Status: status, Result: reason}); err != nil {
		return err
	}
	next.PendingRuleNotes = append(slices.Clip(next.PendingRuleNotes), result.RuleNotes...)
	msg := model.Message{Role: "tool", ToolCallID: call.ID, ToolFailed: true, Content: reason, ReviewFeedback: result.ReviewFeedback}
	if s.replaying != nil {
		next.insertRecoveryReceipt(msg)
	} else {
		next.Messages = append(slices.Clip(next.Messages), msg)
	}
	if len(s.pending) == 1 && s.pending[call.ID] {
		next.finishToolBatch()
	}
	if err := s.save(next); err != nil {
		return err
	}
	delete(s.pending, call.ID)
	delete(s.replaying, call.ID)
	return nil
}

// A sibling's receipt can already exist after a partial parallel batch or
// a selective rerun. Keep the provider's result order when filling the gap.
func (s *snapshot) insertRecoveryReceipt(msg model.Message) {
	at := len(s.Messages)
	for i := len(s.Messages) - 1; i >= 0; i-- {
		calls := s.Messages[i].Calls
		index := slices.IndexFunc(calls, func(c model.Call) bool { return c.ID == msg.ToolCallID })
		if index < 0 {
			continue
		}
		later := make(map[string]bool, len(calls)-index-1)
		for _, c := range calls[index+1:] {
			later[c.ID] = true
		}
		at = i + 1
		for at < len(s.Messages) && s.Messages[at].Role == "tool" && !later[s.Messages[at].ToolCallID] {
			at++
		}
		break
	}
	s.Messages = slices.Insert(slices.Clip(s.Messages), at, msg)
}

func (s *Session) recordOperation(next *snapshot, operation Operation) error {
	operation.StartedAtMS = time.Now().UnixMilli()
	if operation.Status != "started" {
		operation.FinishedAtMS = operation.StartedAtMS
	}
	call := operation.Call
	if call.ID == "" {
		return errors.New("empty tool call ID")
	}
	for i, op := range next.Operations {
		if op.Call.ID != call.ID {
			continue
		}
		if !s.replaying[call.ID] || !op.InterruptedBeforeResult() {
			return fmt.Errorf("tool call %s already recorded", call.ID)
		}
		next.Operations = slices.Clone(next.Operations)
		next.Operations[i] = operation
		next.Messages = slices.DeleteFunc(slices.Clone(next.Messages), func(m model.Message) bool {
			return m.Role == "tool" && m.ToolCallID == call.ID
		})
		return nil
	}
	next.Operations = append(slices.Clip(next.Operations), operation)
	return nil
}

// LastInputTokens reports the input size of the most recent assistant request with usage.
func (s *Session) LastInputTokens() (int64, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := len(s.state.Messages) - 1; i >= 0; i-- {
		m := &s.state.Messages[i]
		if (m.Role == "assistant" || m.Role == model.StopContinuationRole) && m.Usage != nil && m.Usage.Input != nil {
			return *m.Usage.Input, true
		}
	}
	return 0, false
}

// NewestTurnEndMS returns the completion time of the most recent turn.
func (s *Session) NewestTurnEndMS() int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.state.Interrupted || len(s.state.Messages) == 0 {
		return 0
	}
	last := &s.state.Messages[len(s.state.Messages)-1]
	if last.Role != "assistant" || len(last.Calls) != 0 || last.OutputCut != nil || last.TurnSummary == nil {
		return 0
	}
	return last.TurnSummary.CompletedMS
}

// LatestCompletedTurn returns the final assistant summary and the operations
// whose results belong to that turn. Steering messages stay in the same turn.
func (s *Session) LatestCompletedTurn() (model.TurnSummary, []Operation, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	messages := s.state.Messages
	if len(messages) == 0 {
		return model.TurnSummary{}, nil, false
	}
	last := messages[len(messages)-1]
	if last.Role != "assistant" || last.TurnSummary == nil {
		return model.TurnSummary{}, nil, false
	}
	ids := map[string]bool{}
	for i := len(messages) - 2; i >= 0; i-- {
		m := messages[i]
		if m.Role == "user" || m.TurnSummary != nil {
			break
		}
		if m.Role == "tool" {
			ids[m.ToolCallID] = true
		}
	}
	var ops []Operation
	for i := len(s.state.Operations) - 1; i >= 0 && len(ids) > 0; i-- {
		op := s.state.Operations[i]
		if ids[op.Call.ID] {
			delete(ids, op.Call.ID)
			if op.Edit != nil {
				edit := *op.Edit
				op.Edit = &edit
			}
			ops = append(ops, op)
		}
	}
	slices.Reverse(ops)
	return *last.TurnSummary, ops, true
}
