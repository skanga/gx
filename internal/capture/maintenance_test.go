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
	repoGit(t, repo, "init", "-q")
	ctx := context.Background()
	ids := []string{"gone", "closed", "open", "current"}
	refs := map[string]snapshot{}
	for _, id := range ids {
		if id == "open" {
			CopyForkRefs(context.Background(), profile, []SessionCopy{{From: "closed", To: "open"}})
		}
		if err := os.WriteFile(filepath.Join(repo, "file"), []byte(id), 0600); err != nil {
			t.Fatal(err)
		}
		s, err := save(ctx, repo, profile, id, "start")
		if err != nil {
			t.Fatal(err)
		}
		refs[id] = s
	}
	stores, err := filepath.Glob(filepath.Join(profile, "captures", "*", "store.git"))
	if err != nil || len(stores) != 1 {
		t.Fatal(stores, err)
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
	got := repoGit(t, stores[0], "for-each-ref", "--format=%(refname)")
	for _, id := range ids {
		if strings.Contains(got, refs[id].ref) != (id == "open" || id == "current") {
			t.Fatal(id, got)
		}
	}
	if got := repoGit(t, stores[0], "show", refs["open"].ref+"^:file"); got != "closed" {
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
	if got := repoGit(t, stores[0], "show", refs["current"].ref+":file"); got != "current" {
		t.Fatal(got)
	}
}
