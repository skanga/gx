package session

import (
	"strings"
	"testing"

	"gx/internal/model"
)

func TestChildPurpose(t *testing.T) {
	for _, tc := range []struct{ task, want string }{
		{" \n\tReview src/stats.go.  \r\nThen report.", "Review src/stats.go."},
		{"Build\tthe fix", "Build"},
		{"\t \n", ""},
		{strings.Repeat("é", 60), strings.Repeat("é", 48) + "…"},
		{strings.Repeat("x", 100), strings.Repeat("x", 100)},
	} {
		if got := childPurpose(tc.task); got != tc.want {
			t.Errorf("childPurpose(%q) = %q; want %q", tc.task, got, tc.want)
		}
	}
}

func TestChildWorkFromOlderTranscript(t *testing.T) {
	profile, repo := t.TempDir(), t.TempDir()
	parent, err := Open(profile, repo, false)
	if err != nil {
		t.Fatal(err)
	}
	defer parent.Close()
	child, err := parent.OpenChild("reviewer")
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range []model.Message{{Role: "user", Content: "First task\nMore detail"}, {Role: "assistant", Content: "Done."}} {
		if err := child.Append(m); err != nil {
			t.Fatal(err)
		}
	}
	if err := child.Close(); err != nil {
		t.Fatal(err)
	}
	got, err := parent.SavedChildWork("reviewer")
	if err != nil || got != (ChildWork{Purpose: "First task", Outcome: "completed"}) {
		t.Fatal(got, err)
	}
}

func TestInterruptedChildReportEvidence(t *testing.T) {
	s := NewEphemeral(t.TempDir())
	s.state.Messages = []model.Message{
		{Role: "user", ChildWorkID: "older"}, {Role: "assistant", Calls: []model.Call{{ID: "unrelated"}}}, {Role: "assistant", Content: "Old reply."},
		{Role: "user", ChildWorkID: "active"}, {Role: "assistant", Calls: []model.Call{{ID: "changed"}}}, {Role: "tool", ToolCallID: "changed", InterruptedReply: "I updated the test."},
	}
	s.state.Operations = []Operation{
		{Call: model.Call{ID: "unrelated"}, Edit: &model.Edit{Path: "earlier.go"}},
		{Call: model.Call{ID: "changed"}, Edit: &model.Edit{Path: "test.go"}},
	}
	found, completed, text := s.ChildTaskEvidence("active")
	if !found || completed || text != "\n\nWhat it had written:\nI updated the test.\n\nFiles it changed before it ended: test.go" {
		t.Fatal(found, completed, text)
	}
	if found, completed, text = s.ChildTaskEvidence("older"); !found || !completed || text != "Old reply." {
		t.Fatal(found, completed, text)
	}
	if found, _, _ = s.ChildTaskEvidence("queued"); found {
		t.Fatal("queued work looked started")
	}
}
