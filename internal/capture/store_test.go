package capture

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSaveTurnSnapshots(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	profile := t.TempDir()
	put := func(name, body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(root, name), []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	repoGit(t, root, "init", "-q")
	put("tracked", "committed")
	repoGit(t, root, "add", "tracked")
	repoGit(t, root, "commit", "-qm", "fixture")
	indexPath := filepath.Join(root, ".git", "index")
	index, err := os.ReadFile(indexPath)
	if err != nil {
		t.Fatal(err)
	}
	refs := repoGit(t, root, "for-each-ref")
	put("tracked", "dirty")
	put(".env", "secret")
	ctx := context.Background()
	start, err := save(ctx, root, profile, "session", "start")
	if err != nil {
		t.Fatal(err)
	}
	store := filepath.Join(profile, "captures", captureKey(filepath.Join(root, ".git")), "store.git")
	if got := repoGit(t, store, "show", start.commit+":tracked"); got != "dirty" {
		t.Fatal(got)
	}
	if got := repoGit(t, store, "ls-tree", "--name-only", start.tree); got != "tracked\n" {
		t.Fatal(got)
	}
	if err := os.Remove(filepath.Join(root, "tracked")); err != nil {
		t.Fatal(err)
	}
	put("new file", "new")
	end, err := save(ctx, root, profile, "session", "end")
	if err != nil {
		t.Fatal(err)
	}
	if end.ref != start.ref || strings.TrimSpace(repoGit(t, store, "rev-parse", end.commit+"^")) != start.commit {
		t.Fatal("capture history disconnected")
	}
	if got := repoGit(t, store, "ls-tree", "--name-only", end.tree); got != "new file\n" {
		t.Fatal(got)
	}
	if got := repoGit(t, store, "show", end.commit+":new file"); got != "new" {
		t.Fatal(got)
	}
	after, err := os.ReadFile(indexPath)
	if err != nil || !bytes.Equal(index, after) || repoGit(t, root, "for-each-ref") != refs {
		t.Fatal("source Git state changed", err)
	}
}
