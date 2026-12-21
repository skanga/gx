package session

import (
	"encoding/json"
	"slices"
)

func (s *Session) StartCaptures() []json.RawMessage {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := len(s.state.Messages) - 1; i >= 0; i-- {
		if m := s.state.Messages[i]; m.Role == "user" {
			return slices.Clone(m.WorkspaceCaptures)
		}
	}
	return nil
}

func (s *Session) RecordWorkspaceCapture(record json.RawMessage) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	next := s.state
	for i := len(next.Messages) - 1; next.TurnRunning && i >= 0; i-- {
		if next.Messages[i].Role == "user" {
			next.Messages = slices.Clone(next.Messages)
			next.Messages[i].WorkspaceCaptures = append(slices.Clip(next.Messages[i].WorkspaceCaptures), record)
			return s.saveMetadata(next)
		}
	}
	return nil
}
