package session

import (
	"context"
	"errors"
	"os"
	"slices"
	"strings"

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
	// Legacy transcripts can predate saved turn boundaries.
	state.sealFinishedTurns()
	turns, end := len(state.TurnSeals), 0
	if turns > 0 {
		end = state.TurnSeals[turns-1].End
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
	defer s.mu.Unlock()
	i := s.forkPromptIndex(promptIndex)
	for j := len(s.state.TurnSeals) - 1; j >= 0; j-- {
		if seal := s.state.TurnSeals[j]; seal.End <= i {
			return len(seal.Children)
		}
	}
	return 0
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
	whole := end == len(state.Messages)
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
	var roster []forkChild
	var cut int64
	if kind == forkWithChildren && len(state.TurnSeals) > 0 {
		last := state.TurnSeals[len(state.TurnSeals)-1]
		cut, roster = last.FinishedAt, last.Children
		// Older snapshots have only the current roster. Use it at the tip.
		if cut == 0 && whole {
			for _, name := range orderedChildren(state.Children, state.ChildOrder) {
				roster = append(roster, forkChild{Name: name, ID: state.Children[name]})
			}
		}
	}
	state.Children = nil
	state.ChildOrder = nil
	state.ClosedChildren = nil
	state.UserClosedChildren = nil
	state.Summary = nil
	state.ActiveAt = 0
	state.InteractiveAt = 0
	state.Interrupted = len(state.TurnSeals) > 0 && state.TurnSeals[len(state.TurnSeals)-1].Interrupted
	state.Repository = fork.state.Repository
	state.Workspace = ""
	complete, err := fork.copyToolImages(sourceRoot, sourceID, state.Messages)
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
	if err = fork.save(state); err != nil {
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

// Copy a direct child's last completed transcript at the parent fork point.
// Its original writer and outstanding reports stay with the source.
func copyForkChild(sourceRoot, dstRoot, sourceID, dstID, repo string, cut int64, entry forkChild) (string, bool, error) {
	if !validID(entry.ID) || !ValidChildName(entry.Name) {
		return "", false, ErrInvalidSessionID
	}
	src, err := childProfile(sourceRoot, sourceID, false)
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
	child.sealFinishedTurns()
	end := 0
	outcome := ""
	for _, seal := range child.TurnSeals {
		if cut != 0 && seal.FinishedAt > cut {
			break
		}
		end = seal.End
		outcome = "completed"
		if seal.Interrupted {
			outcome = "interrupted"
		}
	}
	work := child.childWork()
	if entry.Working {
		work.Outcome = "cancelled"
	} else if end < len(child.Messages) {
		work.Outcome = outcome
	} else if work.Outcome == "lost" {
		return "", true, nil
	}
	child.ChildWork = &work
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
	if end < len(state.Messages) {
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
			if op.Call.Name == "shell" && op.ShellOwner == "" {
				op.ShellOwner = sourceID
			}
			ops = append(ops, op)
		}
	}
	state.Operations = ops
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
