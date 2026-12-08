package session

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"gx/internal/model"
)

func TestParentFeedbackCapacityAndReplay(t *testing.T) {
	store, repo := t.TempDir(), t.TempDir()
	s, err := Open(store, repo, false)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { s.Close() }()
	if err := s.BeginTurn(model.Message{Role: "user", Content: "Review.", ChildWorkID: "work"}, "system", false); err != nil {
		t.Fatal(err)
	}
	post := func(id, want string) {
		t.Helper()
		got, err := s.PostParentFeedback("work", id, "Review "+id, "")
		if err != nil || got != want {
			t.Fatalf("%s: %q %v", id, got, err)
		}
	}
	for i := 0; i < 64; i++ {
		post(fmt.Sprint(i), "queued")
	}
	post("0", "queued")
	if _, err := s.PostParentFeedback("work", "extra", "extra", "never"); !errors.Is(err, ErrFeedbackCapacity) {
		t.Fatal(err)
	}
	id := s.ID()
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = OpenID(store, repo, id)
	if err != nil {
		t.Fatal(err)
	}
	if s.UnreadParentFeedback() != 64 || s.CurrentChildWork().Reporting() == "never" {
		t.Fatal("incorrect recovered feedback or report rule")
	}
	post("0", "queued")
	_, finish, err := s.StartRequest(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	finish()
	post("0", "applied")
	if _, typed := s.ChildMessageInput(false); len(typed) != 0 {
		t.Fatal("feedback attributed to user", typed)
	}
	post("extra", "queued")
	if s.UnreadParentFeedback() != 1 {
		t.Fatal("applied feedback still counts against capacity")
	}
}

func TestParentRetryEligibilityBelongsToDelegatedWork(t *testing.T) {
	s := NewEphemeral(t.TempDir())
	credit := RequestRetry{CreditsNotice: "Out of credits"}
	rejected := RequestRetry{RejectedNotice: "Rejected"}
	if err := s.BeginRecoveryWait(&credit, "first"); err != nil {
		t.Fatal(err)
	}
	// A provider reply clears request-level retry metadata between tool steps.
	if err := s.Append(model.Message{Role: "assistant", Calls: []model.Call{{ID: "read", Name: "read_file", Arguments: "{}"}}}); err != nil {
		t.Fatal(err)
	}
	if err := s.BeginRecoveryWait(&rejected, "first"); err != nil {
		t.Fatal(err)
	}
	if rejected.ParentMayRetry() {
		t.Fatal("a rejection after an earlier credit wait allowed a parent retry")
	}
	if err := s.BeginRecoveryWait(&rejected, "second"); err != nil {
		t.Fatal(err)
	}
	if !rejected.ParentMayRetry() {
		t.Fatal("earlier work consumed the next task's parent retry")
	}
}
