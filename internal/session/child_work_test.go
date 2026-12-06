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
