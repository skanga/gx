package session

import (
	"context"
	"slices"
	"testing"

	"gx/internal/model"
)

func TestReviewRootRequestsUseRetainedHumanPrompts(t *testing.T) {
	s := Session{state: snapshot{Messages: []model.Message{
		{Role: "user", Content: "first"}, {Role: "assistant", Content: "done"},
		{Role: "user", Content: "current"}, {Role: "assistant", Calls: []model.Call{{ID: "call"}}},
		{Role: "tool", Content: "tool output"}, {Role: "user", ChildMail: true, Content: "child report"},
		{Role: "user", RuntimeNote: true, Content: "runtime text"}, {Role: "user", CompactionHandoff: true, Content: "summary"},
	}}}
	check := func(want []string, count int) {
		t.Helper()
		got, n := s.ReviewRootRequests(context.Background())
		if !slices.Equal(want, got) || n != count {
			t.Fatalf("got %q and %d omitted, want %q and %d", got, n, want, count)
		}
	}
	check([]string{"first", "current"}, 0)
	s.state.Checkpoints = []Checkpoint{{End: 4, WithinTurn: true}}
	check([]string{"current"}, 1)
	s.state.Checkpoints[0].WithinTurn = false
	check(nil, 1)
}
