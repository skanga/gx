package session

import (
	"testing"

	"gx/internal/model"
)

func TestReopenEditorKeepsCrashResumable(t *testing.T) {
	root, repo := t.TempDir(), t.TempDir()
	s, err := Open(root, repo, false)
	requireOK(t, err)
	requireOK(t, s.OpenEditor())
	requireOK(t, s.BeginTurn(model.Message{Role: "user", Content: "fix tests"}, "system", false))
	requireOK(t, s.SaveEditorSteering([]string{"queued"}, nil))
	id := s.ID()
	requireOK(t, s.Close())
	before, err := Inspect(root, repo, id, 1)
	requireOK(t, err)
	if before.Total != 0 || before.Language != "und" {
		t.Fatal(before)
	}
	for i := 0; i < 2; i++ {
		s, err = OpenID(root, repo, id)
		requireOK(t, err)
		requireOK(t, s.OpenEditor())
		if title, _ := s.DisplayMetadata(); title != "fix tests" {
			t.Fatal(title)
		}
		draft, err := s.TakeRestoredDraft()
		requireOK(t, err)
		if i == 0 && (draft == nil || len(draft.Prompts) != 1 || draft.Prompts[0].Content != "queued") || i == 1 && draft != nil {
			t.Fatal(draft)
		}
		detail, err := Inspect(root, repo, id, 1)
		requireOK(t, err)
		if detail.Total != 1 || detail.History[0].Kind != "interrupted" || detail.History[0].User.Text != "fix tests" || !s.HasPendingTurn() || s.state.TurnCrashes != 0 {
			t.Fatal(detail)
		}
		requireOK(t, s.Close())
	}
	fork, err := ForkID(root, repo, id)
	requireOK(t, err)
	if fork.Turns != 1 {
		t.Fatal(fork)
	}
	copy, err := OpenID(root, repo, fork.ForkID)
	requireOK(t, err)
	if copy.HasPendingTurn() || copy.state.Summary.Title != "Untitled session" {
		t.Fatal(copy.state.Summary)
	}
	requireOK(t, copy.Close())
	s, err = OpenID(root, repo, id)
	requireOK(t, err)
	defer s.Close()
	requireOK(t, s.OpenEditor())
	system, stopped, err := s.ClaimPendingTurn(PendingTurnClaim{Editor: true})
	requireOK(t, err)
	if stopped || system != "system" || s.state.TurnCrashes != 1 {
		t.Fatal(system, stopped)
	}
	requireOK(t, s.MarkInterrupted(""))
	if s.state.Summary.Turns != 2 {
		t.Fatalf("catalog should count interrupted and continued segments: %+v", s.state.Summary)
	}
	detail, err := Inspect(root, repo, id, 1)
	requireOK(t, err)
	if detail.Total != 1 || detail.Language != "und-Latn" || detail.History[0].Execution == nil || len(detail.History[0].Execution.Steering) != 1 || detail.History[0].Execution.Steering[0].Text != resumeNotice {
		t.Fatal(detail)
	}
}
