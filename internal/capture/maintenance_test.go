package capture

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gx/internal/filelock"
)

func TestEvictOnlyInactiveSessions(t *testing.T) {
	profile, repo := t.TempDir(), t.TempDir()
	key := captureKey(repo)
	store := filepath.Join(profile, "captures", key, "store.git")
	repoGit(t, repo, "init", "--bare", "--template=", "-q", store)
	ctx := context.Background()
	ids := []string{"gone", "closed", "open", "current"}
	refs := map[string]string{}
	for _, id := range ids {
		if id == "open" {
			copyStoreRefs(ctx, store, SessionCopy{From: "closed", To: "open"})
		}
		if err := os.WriteFile(filepath.Join(repo, "file"), []byte(id), 0600); err != nil {
			t.Fatal(err)
		}
		ref := "refs/gx/sessions/" + captureKey(id) + "/" + key
		repoGit(t, store, "symbolic-ref", "HEAD", ref)
		repoGit(t, store, "--work-tree="+repo, "add", "--", "file")
		repoGit(t, store, "--work-tree="+repo, "commit", "-qm", id)
		refs[id] = ref
	}
	lockPath := filepath.Join(t.TempDir(), "open.lock")
	lock, err := filelock.Try(lockPath)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	sessions := func() ([]SessionLease, error) {
		return []SessionLease{{ID: "open", Lock: lockPath, Exists: true}, {ID: "closed", Lock: filepath.Join(profile, "closed.lock"), Exists: true}}, nil
	}
	if err := maintain(ctx, profile, "current", 1, 1, sessions); err != nil {
		t.Fatal(err)
	}
	got := repoGit(t, store, "for-each-ref", "--format=%(refname)")
	for _, id := range ids {
		if strings.Contains(got, refs[id]) != (id == "open" || id == "current") {
			t.Fatal(id, got)
		}
	}
	if got := repoGit(t, store, "show", refs["open"]+"^:file"); got != "closed" {
		t.Fatal("fork lost inherited objects", got)
	}
	data, err := os.ReadFile(filepath.Join(profile, "captures", "evictions.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	if len(lines) != 4 {
		t.Fatal(string(data))
	}
	for i, line := range lines {
		var r struct {
			Phase, Reason string
			Refs          int
		}
		if err := json.Unmarshal([]byte(line), &r); err != nil || r.Phase != []string{"intent", "done"}[i%2] || r.Reason != []string{"orphan", "budget"}[i/2] || r.Refs != 1 {
			t.Fatal(line, err)
		}
	}
	if got := repoGit(t, store, "show", refs["current"]+":file"); got != "current" {
		t.Fatal(got)
	}
}
