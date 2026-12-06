package session

import (
	"errors"
	"gx/internal/model"
	"strings"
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
	if err != nil {
		return result, err
	}
	if err = validateCheckpoints(state); err != nil {
		return result, err
	}
	// Legacy transcripts can predate saved turn boundaries.
	state.sealFinishedTurns()
	turns, end := len(state.TurnSeals), 0
	if turns > 0 {
		end = state.TurnSeals[turns-1].End
	}
	fork, complete, err := copyPrefix(root, id, state, end)
	if err != nil {
		return result, err
	}
	defer fork.Close()
	return ForkResult{Kind: "session_fork", SourceID: id, ForkID: fork.ID(), Repository: state.workspace(), Turns: turns, FilesComplete: complete}, nil
}

// ForkBefore copies the history preceding the selected user message. The
// returned session is already locked and the prompt is an unsent draft.
func (s *Session) ForkBefore(root string, promptIndex int) (*Session, model.Message, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.lock == nil {
		return nil, model.Message{}, errors.New("no saved session to fork")
	}
	for i, m := range s.state.Messages {
		if m.Role != "user" {
			continue
		}
		if promptIndex == 0 {
			state := s.state
			state.sealFinishedTurns()
			dst, _, err := copyPrefix(root, s.id, state, i)
			m.ModelCalls = nil
			m.TurnSummary = nil
			m.SentAtMS = 0
			return dst, m.Clone(), err
		}
		promptIndex--
	}
	return nil, model.Message{}, errors.New("fork prompt does not exist")
}

func copyPrefix(root, sourceID string, state snapshot, end int) (*Session, bool, error) {
	state.ChildTasks = nil
	state.ChildReports = nil
	state.PendingEditorInputs = nil
	state.PendingSteering = nil
	state.PendingPrompts = nil
	state.RequestRetry = nil
	state.SuspendedSystem, state.TurnRunning, state.TurnCrashes = nil, false, 0
	for i, checkpoint := range state.Checkpoints {
		if checkpoint.End > end {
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
	fork, err := newSavedCopy(root, state.workspace())
	if err != nil {
		return nil, false, err
	}
	if state.Title == "" && state.Summary != nil && state.Summary.Title != "Untitled session" {
		state.Title = state.Summary.Title
	}
	if state.Title != "" && !strings.HasSuffix(state.Title, " (fork)") {
		state.Title += " (fork)"
	}
	state.Children = nil
	state.ChildOrder = nil
	state.ClosedChildren = nil
	state.Summary = nil
	state.ActiveAt = 0
	state.InteractiveAt = 0
	state.Interrupted = len(state.TurnSeals) > 0 && state.TurnSeals[len(state.TurnSeals)-1].Interrupted
	if state.Repository != fork.state.Repository {
		// Digests include the origin workspace. The copy has its own origin.
		state.Repository = fork.state.Repository
		state.TurnSeals = nil
	}
	state.Workspace = ""
	complete, err := fork.copyToolImages(sourceID, state.Messages)
	if err != nil {
		fork.Close()
		return nil, false, err
	}
	if err = fork.save(state); err != nil {
		fork.Close()
		return nil, false, err
	}
	return fork, complete, nil
}
