package session

import (
	"context"
	"encoding/json"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"gx/internal/capture"
	"gx/internal/filelock"
	"gx/internal/model"
)

func TestForkPinsCaptureRefs(t *testing.T) {
	root, repo := t.TempDir(), t.TempDir()
	cmd := exec.Command("git", "init", "-q", repo)
	if err := cmd.Run(); err != nil {
		t.Fatal(err)
	}
	s, err := Open(root, repo, false)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for _, m := range []model.Message{{Role: "user", Content: "one"}, {Role: "assistant", Content: "finished"}, {Role: "user", Content: "two"}, {Role: "assistant", Content: "finished"}} {
		if err := s.Append(m); err != nil {
			t.Fatal(err)
		}
	}
	get := func(id string) string {
		t.Helper()
		var record struct{ Commit, Ref string }
		raw := capture.Record(context.Background(), repo, root, id, "start", "")
		if err := json.Unmarshal(raw, &record); err != nil || record.Commit == "" {
			t.Fatalf("%s: %v", raw, err)
		}
		return record.Commit
	}
	source := get(s.ID())
	stores, err := filepath.Glob(filepath.Join(root, "captures", "*", "store.git"))
	if err != nil || len(stores) != 1 {
		t.Fatal(stores, err)
	}
	refs := func() []string {
		out, err := exec.Command("git", "--git-dir", stores[0], "for-each-ref", "--format=%(objectname)").Output()
		if err != nil {
			t.Fatal(err)
		}
		return strings.Fields(string(out))
	}
	lock, err := filelock.Try(filepath.Join(filepath.Dir(stores[0]), "capture.lock"))
	if err != nil {
		t.Fatal(err)
	}
	fork, _, err := s.ForkBefore(root, 1)
	if err != nil {
		lock.Close()
		t.Fatal(err)
	}
	if err := lock.Close(); err != nil {
		t.Fatal(err)
	}
	if err := fork.Close(); err != nil {
		t.Fatal(err)
	}
	if got := refs(); len(got) != 2 || got[0] != source || got[1] != source {
		t.Fatal(got)
	}
	next := get(fork.ID())
	capture.CopyForkRefs(context.Background(), root, []capture.SessionCopy{{From: s.ID(), To: fork.ID()}})
	if got := refs(); len(got) != 2 || got[0] == got[1] || (got[0] != next && got[1] != next) {
		t.Fatal(got)
	}
}
