package session

import (
	"errors"
	"slices"

	"gx/internal/model"
)

// Only requests made during a turn belong to its execution history. Storing
// them on the user message includes them in the turn seal and fork boundary.
func (s *Session) RecordModelCall(r model.CallRecord, progress *model.TurnSummary) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	next := s.state
	if !next.TurnRunning {
		return nil
	}
	for i := len(next.Messages) - 1; i >= 0; i-- {
		m := next.Messages[i]
		switch m.Role {
		case "assistant":
			if m.StandaloneResponse || len(m.Calls) > 0 && !m.InterruptedTool {
				r.AfterSteps++
			}
		case "steering":
			r.AfterSteering++
		case "user":
			next.Messages = slices.Clone(next.Messages)
			records := slices.Clip(m.ModelCalls)
			r = r.Clone()
			if r.Estimate != nil {
				r.Estimate.Checkpoints = len(next.Checkpoints)
			}
			next.Messages[i].ModelCalls = append(records, r)
			if progress != nil {
				v := *progress
				next.PendingProgress = &v
			}
			return s.saveMetadata(next)
		}
	}
	return errors.New("running turn has no user message")
}
