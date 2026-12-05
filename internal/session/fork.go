package session

import (
	"encoding/json"
	"errors"
	"fmt"
	"gx/internal/model"
	"path/filepath"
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
	var result ForkResult
	if id == "last" {
		ids, err := List(root, repo)
		if err != nil {
			return result, err
		}
		if len(ids) == 0 {
			return result, errors.New("no saved sessions")
		}
		id = ids[0]
	}
	if !validID(id) {
		return result, errors.New("invalid session ID")
	}
	dir, repo, err := location(root, repo)
	if err != nil {
		return result, err
	}
	f, err := openForListing(filepath.Join(dir, id+".json"))
	if err != nil {
		return result, err
	}
	defer f.Close()
	var state snapshot
	if err = json.NewDecoder(f).Decode(&state); err != nil {
		return result, err
	}
	if state.Version != 1 || state.Repository != repo {
		return result, fmt.Errorf("incompatible session %s", id)
	}
	end, turns := 0, 0
	for i, m := range state.Messages {
		if m.Role == "assistant" && len(m.Calls) == 0 {
			end = i + 1
			turns++
		}
	}
	fork, err := copyPrefix(root, state, end)
	if err != nil {
		return result, err
	}
	defer fork.Close()
	return ForkResult{Kind: "session_fork", SourceID: id, ForkID: fork.ID(), Repository: repo, Turns: turns, FilesComplete: true}, nil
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
			dst, err := copyPrefix(root, s.state, i)
			return dst, m.Clone(), err
		}
		promptIndex--
	}
	return nil, model.Message{}, errors.New("fork prompt does not exist")
}

func copyPrefix(root string, state snapshot, end int) (*Session, error) {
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
	fork, err := Open(root, state.Repository, false)
	if err != nil {
		return nil, err
	}
	if state.Title == "" && state.Summary != nil && state.Summary.Title != "Untitled session" {
		state.Title = state.Summary.Title
	}
	if state.Title != "" && !strings.HasSuffix(state.Title, " (fork)") {
		state.Title += " (fork)"
	}
	state.Summary = nil
	state.ActiveAt = 0
	state.Interrupted = false
	if err = fork.save(state); err != nil {
		fork.Close()
		return nil, err
	}
	return fork, nil
}
