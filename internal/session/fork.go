package session

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"gx/internal/capture"
	"gx/internal/model"
)

type ForkResult struct {
	Kind          string `json:"kind"`
	SourceID      string `json:"source_id"`
	ForkID        string `json:"fork_id"`
	Repository    string `json:"workspace_root"`
	Turns         int    `json:"history_turns"`
	CopiedAgents  int    `json:"copied_agents"`
	FilesComplete bool   `json:"files_complete"`
}

// Fork takes one atomic snapshot without acquiring the source session's writer
// lock. A live turn remains owned by the source until its final reply is saved.
func Fork(root, repo, id string) (ForkResult, error) {
	if id == "last" {
		latest, err := LatestSummary(root, repo)
		if err != nil {
			return ForkResult{}, err
		}
		id = latest.ID
	}
	return ForkID(root, repo, id)
}

// ForkID always treats the argument as an exact ID, including the word "last".
func ForkID(root, repo, id string) (ForkResult, error) {
	var result ForkResult
	if !sessionIDPattern.MatchString(id) || strings.HasPrefix(id, ".") {
		return result, ErrInvalidSessionID
	}
	state, err := readSnapshot(root, repo, id)
	if errors.Is(err, os.ErrNotExist) {
		return forkFXJournal(root, id)
	}
	if err != nil {
		return result, err
	}
	// Seal only the copy. The original editor can still resume this turn.
	if state.EditorRecovered && state.TurnRunning {
		state.Interrupted = true
	}
	// Legacy transcripts can predate saved turn boundaries.
	state.sealFinishedTurns()
	if state.EditorRecovered && state.TurnRunning && len(state.TurnSeals) > 0 {
		state.TurnSeals[len(state.TurnSeals)-1].EditorContinuations = state.TurnCrashes
	}
	turns, end := len(state.TurnSeals), 0
	if turns > 0 {
		end = state.TurnSeals[turns-1].End
	}
	if turns == 0 && state.TurnRunning {
		state.EmptyLiveFork = true
	}
	fork, complete, err := copyForkPrefix(root, root, id, state, end, forkWithChildren)
	if err != nil {
		return result, err
	}
	defer fork.Close()
	return ForkResult{Kind: "session_fork", SourceID: id, ForkID: fork.ID(), Repository: state.workspace(), Turns: fork.state.restoredHistoryLen(), CopiedAgents: len(fork.state.Children), FilesComplete: complete}, nil
}

// ForkBefore copies the history preceding the selected user message. The
// returned session is already locked and the prompt is an unsent draft.
func (s *Session) ForkBefore(root string, promptIndex int) (*Session, model.Message, error) {
	return s.ForkBeforeWithChildren(root, promptIndex, true)
}

// ForkChildCount returns the roster size before the selected editable prompt.
func (s *Session) ForkChildCount(promptIndex int) int {
	s.mu.Lock()
	i := s.forkPromptIndex(promptIndex)
	point := s.state.forkBoundary(i)
	repo := s.state.workspace()
	root := filepath.Dir(filepath.Dir(filepath.Dir(s.path)))
	s.mu.Unlock()
	if len(point.Children) == 0 {
		return 0
	}
	dir, err := childProfile(root, s.id, false)
	if errors.Is(err, os.ErrNotExist) {
		return 0
	}
	if err != nil {
		return len(point.Children)
	}
	count := 0
	for _, entry := range point.Children {
		child, err := readSnapshot(dir, repo, entry.ID)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err == nil {
			child.restoreForkOutcome(point.FinishedAt, entry.Working)
			if child.ChildWork.Outcome == "lost" {
				continue
			}
		}
		count++
	}
	return count
}

func (s snapshot) forkBoundary(end int) turnSeal {
	for i := len(s.TurnSeals) - 1; i >= 0; i-- {
		if s.TurnSeals[i].End <= end {
			return s.TurnSeals[i]
		}
	}
	return turnSeal{}
}

func (s *Session) forkPromptIndex(index int) int {
	for i, m := range s.state.Messages {
		if m.IsForkPrompt() {
			if index == 0 {
				return i
			}
			index--
		}
	}
	return -1
}

// ForkBeforeWithChildren applies the interactive picker's child-copy choice.
func (s *Session) ForkBeforeWithChildren(root string, promptIndex int, includeChildren bool) (*Session, model.Message, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.lock == nil {
		return nil, model.Message{}, errors.New("no saved session to fork")
	}
	i := s.forkPromptIndex(promptIndex)
	if i < 0 {
		return nil, model.Message{}, errors.New("fork prompt does not exist")
	}
	state := s.state
	state.sealFinishedTurns()
	kind := forkWithoutChildren
	if includeChildren {
		kind = forkWithChildren
	}
	dst, _, err := copyForkPrefix(root, root, s.id, state, i, kind)
	if err == nil {
		dst.SetLaunchEffort(s.launchEffort)
	}
	m := state.Messages[i].Clone()
	m.WorkspaceCaptures = nil
	m.ModelCalls = nil
	m.TurnSummary = nil
	m.SentAtMS = 0
	return dst, m, err
}

type forkKind int

const (
	forkWithChildren forkKind = iota
	forkWithoutChildren
	forkChildCopy
)

func copyForkPrefix(sourceRoot, dstRoot, sourceID string, state snapshot, end int, kind forkKind) (*Session, bool, error) {
	var roster []forkChild
	var cut int64
	if kind == forkWithChildren {
		point := state.forkBoundary(end)
		cut, roster = point.FinishedAt, point.Children
		// A conversation can own children before its first visible turn.
		// Older snapshots also keep only the current roster at the tip.
		if cut == 0 && end == len(state.Messages) && len(roster) == 0 {
			roster = state.forkRoster()
		}
	}
	state.LegacyCleanupFingerprint = ""
	state.LegacyIndexedChildren = nil
	state.LegacyOmittedFiles = nil
	if kind != forkChildCopy {
		state.trimFinishedCheckpoints(end)
	}
	state.trimForkHistory(sourceID, end)
	fork, err := newSavedCopy(dstRoot, state.workspace())
	if err != nil {
		return nil, false, err
	}
	if state.Title == "" && state.Summary != nil && state.Summary.Title != "Untitled session" {
		state.Title = state.Summary.Title
	}
	if kind != forkChildCopy && state.Title != "" && !strings.HasSuffix(state.Title, " (fork)") {
		state.Title += " (fork)"
	}
	state.Children = nil
	state.ChildOrder = nil
	state.ClosedChildren = nil
	state.UserClosedChildren = nil
	untitled := state.Summary != nil && state.Summary.Title == "Untitled session" && state.Title == ""
	state.Summary = nil
	state.ActiveAt = 0
	state.InteractiveAt = 0
	state.Interrupted = len(state.TurnSeals) > 0 && state.TurnSeals[len(state.TurnSeals)-1].Interrupted
	state.Repository = fork.state.Repository
	state.Workspace = ""
	complete, err := fork.copySessionArtifacts(sourceRoot, sourceID, &state)
	if err != nil {
		fork.Close()
		return nil, false, err
	}
	remapped := map[string]string{}
	for _, entry := range roster {
		id, filesOK, err := copyForkChild(sourceRoot, dstRoot, sourceID, fork.id, state.Repository, cut, entry)
		if err != nil {
			fork.Close()
			return nil, false, err
		}
		if id == "" {
			continue
		}
		complete = complete && filesOK
		if state.Children == nil {
			state.Children = map[string]string{}
		}
		state.Children[entry.Name] = id
		state.ChildOrder = append(state.ChildOrder, entry.Name)
		remapped[entry.ID] = id
	}
	state.rebindForkSeals(remapped)
	if err = fork.saveFork(state, untitled); err != nil {
		fork.Close()
		return nil, false, err
	}
	if kind != forkChildCopy {
		pairs := []capture.SessionCopy{{From: sourceID, To: fork.id}}
		for _, child := range roster {
			if id := remapped[child.ID]; id != "" {
				pairs = append(pairs, capture.SessionCopy{From: child.ID, To: id})
			}
		}
		fork.forkCapture = startCaptureJob(func(ctx context.Context) { capture.CopyForkRefs(ctx, sourceRoot, pairs) })

	}
	return fork, complete, nil
}

// An untitled source keeps its catalog placeholder. Leave the actual
// title unset so future turns can still supply one.
func (s *Session) saveFork(state snapshot, untitled bool) error {
	if !untitled {
		return s.save(state)
	}
	now := time.Now()
	summary := summarize(state, now.UnixMilli())
	summary.Title = "Untitled session"
	return s.saveWithSummary(state, now.UnixNano(), summary)
}

// Copy a direct child's last completed transcript at the parent fork point.
// Its original writer and outstanding reports stay with the source.
func copyForkChild(sourceRoot, dstRoot, sourceID, dstID, repo string, cut int64, entry forkChild) (string, bool, error) {
	if !validID(entry.ID) || !ValidChildName(entry.Name) {
		return "", false, ErrInvalidSessionID
	}
	src, err := childProfile(sourceRoot, sourceID, false)
	if errors.Is(err, os.ErrNotExist) {
		return "", true, nil
	}
	if err != nil {
		return "", false, err
	}
	child, err := readSnapshot(src, repo, entry.ID)
	if errors.Is(err, os.ErrNotExist) {
		return "", true, nil
	}
	if err != nil {
		return "", false, err
	}
	end := child.restoreForkOutcome(cut, entry.Working)
	if child.ChildWork.Outcome == "lost" {
		return "", true, nil
	}
	dir, err := childProfile(dstRoot, dstID, true)
	if err != nil {
		return "", false, err
	}
	copied, ok, err := copyForkPrefix(src, dir, entry.ID, child, end, forkChildCopy)
	if err != nil {
		return "", false, err
	}
	return copied.id, ok, copied.Close()
}

// Trim the settled outcomes alongside the child's transcript. Older snapshots
// have only the latest outcome, so infer earlier ones from their turn seals.
func (s *snapshot) restoreForkOutcome(cut int64, working bool) int {
	s.sealFinishedTurns()
	work := s.childWork()
	end := 0
	inferred := ""
	for _, seal := range s.TurnSeals {
		if cut != 0 && seal.FinishedAt > cut {
			break
		}
		end = seal.End
		inferred = "completed"
		if seal.Interrupted {
			inferred = "interrupted"
		}
	}
	n := len(s.ChildOutcomes)
	for cut != 0 && n > 0 && s.ChildOutcomes[n-1].At > cut {
		n--
	}
	switch {
	case working:
		work.Outcome = "cancelled"
	case n > 0:
		work.Outcome = s.ChildOutcomes[n-1].Outcome
	case n < len(s.ChildOutcomes) || end < len(s.Messages):
		work.Outcome = inferred
	}
	s.ChildOutcomes = s.ChildOutcomes[:n:n]
	if working {
		if cut == 0 {
			cut = time.Now().UnixNano()
		}
		s.ChildOutcomes = append(s.ChildOutcomes, childOutcomeChange{At: cut, Outcome: work.Outcome})
	}
	s.ChildWork = &work
	return end
}

func (state *snapshot) trimForkHistory(sourceID string, end int) {
	if state.RecoveredOutputs != nil && end <= state.RecoveredOutputs.PromptIndex {
		state.RecoveredOutputs = nil
	}
	state.trimPermissionHistory(end)
	state.ChildTasks = nil
	state.InterruptedChildWorkID = ""
	state.ChildWaitWorkID = ""
	state.ChildReports = nil
	state.PendingEditorInputs = nil
	state.PendingHostSteers = nil
	state.RestoredDraft = nil
	state.PendingSteering = nil
	state.PendingApprovalFeedback = nil
	state.PendingRuleNotes = nil
	state.DeferredFeedback = nil
	state.PendingPrompts = nil
	state.PendingFollowUps = nil
	state.RequestRetry = nil
	state.SuspendedSystem, state.TurnRunning, state.TurnCrashes = nil, false, 0
	for i, checkpoint := range state.Checkpoints {
		if !checkpoint.existsAt(*state, end) {
			state.Checkpoints = state.Checkpoints[:i]
			break
		}
	}
	if language := state.forkBoundary(end).ForkLanguage; language != "" {
		state.Language = language
	} else if end < len(state.Messages) && !state.EmptyLiveFork {
		state.Language = ""
	}
	state.Messages = state.Messages[:end]
	state.trimSeals(end)
	included := map[string]bool{}
	for _, m := range state.Messages {
		for _, call := range m.Calls {
			included[call.ID] = true
		}
	}
	var ops []Operation
	for _, op := range state.Operations {
		if included[op.Call.ID] {
			ops = append(ops, op)
		}
	}
	state.Operations = ops
	state.preserveShellOwners(sourceID)
}

// Older snapshots implicitly assigned terminals to the session itself.
// Make that ownership explicit before sealing a copy under a new ID.
func (state *snapshot) preserveShellOwners(sourceID string) {
	for i := range state.Operations {
		op := &state.Operations[i]
		if op.Call.Name == "shell" && op.ShellOwner == "" {
			op.ShellOwner = sourceID
		}
	}
}

func (state *snapshot) rebindForkSeals(remapped map[string]string) {
	// A copied turn belongs to the new workspace and references only children
	// owned by this fork. Recompute its checksum after rebinding those IDs.
	state.TurnSeals = slices.Clone(state.TurnSeals)
	start := 0
	opsByID := state.operationIndex()
	for i := range state.TurnSeals {
		seal := &state.TurnSeals[i]
		var children []forkChild
		for _, entry := range seal.Children {
			if id := remapped[entry.ID]; id != "" {
				entry.ID = id
				children = append(children, entry)
			}
		}
		seal.Children = children
		seal.Digest = state.turnDigest(start, *seal, opsByID)
		start = seal.End
	}
}
