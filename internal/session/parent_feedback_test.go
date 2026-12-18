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

func TestParentFeedbackWaitsForRetriedToolReply(t *testing.T) {
	s := NewEphemeral(t.TempDir())
	ctx := context.Background()
	requireOK(t, s.BeginTurn(model.Message{Role: "user", Content: "Review.", ChildWorkID: "work", ParentAuthored: true}, "system", false))
	request, finish, err := s.StartRequest(ctx, "")
	requireOK(t, err)
	retry := RequestRetry{Attempt: 1, RejectedNotice: "Rejected", Cause: "invalid_request"}
	requireOK(t, s.BeginRecoveryWait(&retry, "work"))
	_, err = s.PostParentFeedback("work", "note", "Check the tests.", "")
	requireOK(t, err)
	if !errors.Is(context.Cause(request), ErrSteered) {
		t.Fatal("feedback did not release the first recovery wait")
	}
	finish()

	_, finish, err = s.StartRequest(ctx, "")
	requireOK(t, err)
	finish()
	if s.RequestRetry().WaitingForChoice() || s.UnreadParentFeedback() != 1 || len(s.Messages()) != 1 {
		t.Fatal("retry should contain only the original prompt")
	}
	call := model.Call{ID: "read", Name: "read_file", Arguments: `{"path":"notes.txt"}`}
	requireOK(t, s.AppendReply(model.Message{Role: "assistant", Calls: []model.Call{call}}))
	requireOK(t, s.Start(call, "allow"))
	requireOK(t, s.Finish(call.ID, "completed", "notes", nil))
	for i := 0; i < 2; i++ {
		_, finish, err = s.StartRequest(ctx, "")
		requireOK(t, err)
		finish()
		messages := s.Messages()
		if len(messages) != 4 || messages[2].Role != "tool" || messages[3].ParentFeedbackID != "note" || s.UnreadParentFeedback() != 0 {
			t.Fatalf("expected one feedback message after the tool result, got %+v", messages)
		}
	}
}
