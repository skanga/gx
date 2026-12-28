package session

import (
	"testing"

	"gx/internal/model"
)

func TestReplacementSurvivesInterrupt(t *testing.T) {
	s := newSession(t, t.TempDir(), t.TempDir())
	requireOK(t, s.BeginTurn(model.Message{Role: "user", Content: "start"}, "system", true))
	requireOK(t, s.QueueSteering("old feedback", nil, ""))
	role, err := s.QueueReplacement(model.Message{Content: "retry"})
	requireOK(t, err)
	requireOK(t, s.InterruptTurn("", nil))
	if role != "user" || len(s.state.PendingSteering) != 0 || len(s.state.PendingPrompts) != 1 || s.state.PendingPrompts[0].Content != "retry" {
		t.Fatalf("role %q, steering %#v, prompts %#v", role, s.state.PendingSteering, s.state.PendingPrompts)
	}
}
