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

func TestSavedFXAuthorInPermissionReview(t *testing.T) {
	for _, tc := range []struct {
		by          string
		human, fork bool
	}{
		{`"user"`, true, true},
		{`"\u0075ser"`, true, true},
		{`"parent"`, false, true},
		{`"child"`, false, false},
		{`"unknown"`, false, false},
		{`[117,115,101,114]`, false, false},
	} {
		t.Run(tc.by, func(t *testing.T) {
			root, repo := t.TempDir(), t.TempDir()
			const id = "SavedAuthor"
			fxFamilyFixture(t, root, repo)(id, "root", "",
				`"kind":"turn_started","turn":1`,
				`"kind":"item","turn":1,"type":"user","data":{"text":"saved request","images":[]}`,
				`"kind":"item","turn":1,"type":"author","data":{"by":`+tc.by+`}`,
				`"kind":"item","turn":1,"type":"assistant","data":{"text":"done"}`,
				`"kind":"item","turn":1,"type":"turn_end","data":{"files":[]}`,
				`"kind":"turn_committed","turn":1`)
			for i := 0; i < 2; i++ {
				s, err := OpenStoredID(root, repo, id)
				requireOK(t, err)
				req, _, _ := s.PermissionReviewContext(context.Background(), "")
				history, _ := s.ReviewRootRequests(context.Background())
				fork := s.Messages()[0].IsForkPrompt()
				requireOK(t, s.Close())
				if (req == "saved request") != tc.human || slices.Contains(history, "saved request") != tc.human || fork != tc.fork {
					t.Fatalf("open %d: request %q, history %q, fork %v", i, req, history, fork)
				}
			}
		})
	}
}
