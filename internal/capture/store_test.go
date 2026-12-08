package capture

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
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

func TestCaptureNonUTF8GitPaths(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows filenames use Unicode")
	}
	repo, profile := t.TempDir(), t.TempDir()
	repoGit(t, repo, "init", "-q")
	file, secret := "caf\xe9.txt", "\xff.key"
	for _, name := range []string{file, secret} {
		if err := os.WriteFile(filepath.Join(repo, name), []byte("contents"), 0600); err != nil {
			if errors.Is(err, syscall.EILSEQ) {
				t.Skip("filesystem requires UTF-8 filenames")
			}
			t.Fatal(err)
		}
	}
	raw := Record(context.Background(), repo, profile, "session", "start", "")
	var record struct {
		Status, Reason, Tree string
		Excluded             exclusions
	}
	if err := json.Unmarshal(raw, &record); err != nil {
		t.Fatal(err)
	}
	if record.Status != "partial" || record.Reason != "sensitive" || len(record.Excluded.Sample) != 1 || record.Excluded.Sample[0].PathHex != hex.EncodeToString([]byte(secret)) {
		t.Fatalf("%s", raw)
	}
	stores, err := filepath.Glob(filepath.Join(profile, "captures", "*", "store.git"))
	if err != nil || len(stores) != 1 {
		t.Fatal(stores, err)
	}
	if got := repoGit(t, stores[0], "ls-tree", "--name-only", "-z", record.Tree); got != file+"\x00" {
		t.Fatalf("tree contains %q", got)
	}
	if got := repoGit(t, stores[0], "show", record.Tree+":"+file); got != "contents" {
		t.Fatal(got)
	}
}

func TestCaptureRefusesSparseIndex(t *testing.T) {
	repo, profile := t.TempDir(), t.TempDir()
	repoGit(t, repo, "init", "-q")
	for _, d := range []string{"in", "out"} {
		if err := os.Mkdir(filepath.Join(repo, d), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(repo, d, "file"), []byte(d), 0600); err != nil {
			t.Fatal(err)
		}
	}
	repoGit(t, repo, "add", ".")
	repoGit(t, repo, "commit", "-qm", "sparse fixture")
	head := strings.TrimSpace(repoGit(t, repo, "rev-parse", "HEAD"))
	repoGit(t, repo, "sparse-checkout", "set", "--cone", "--sparse-index", "in")
	index := filepath.Join(repo, ".git", "index")
	before, err := os.ReadFile(index)
	if err != nil {
		t.Fatal(err)
	}
	raw := Record(context.Background(), repo, profile, "valid-id", "start", "")
	var record struct {
		Reason, Status, Head, Ref string
		Tree                      *string
	}
	if err := json.Unmarshal(raw, &record); err != nil {
		t.Fatal(err)
	}
	if record.Reason != "index_sparse" || record.Status != "unavailable" || record.Head != head || record.Ref == "" || record.Tree != nil {
		t.Fatalf("%s", raw)
	}
	if _, err := os.Stat(filepath.Join(profile, "captures")); !os.IsNotExist(err) {
		t.Fatal(err)
	}
	after, err := os.ReadFile(index)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatal("source index changed", err)
	}
	repoGit(t, repo, "sparse-checkout", "set", "--cone", "--no-sparse-index", "in")
	s, err := save(context.Background(), repo, profile, "valid-id", "start")
	if err != nil || s.tree != strings.TrimSpace(repoGit(t, repo, "rev-parse", "HEAD^{tree}")) {
		t.Fatal(s, err)
	}
}

func TestInvalidRequestLeavesProfileUntouched(t *testing.T) {
	repo, profile := t.TempDir(), t.TempDir()
	for _, id := range []string{"", "../escape", "a/b", "a b", ".hidden", "index.jsonl", "index.lock", "x\n", strings.Repeat("a", 256)} {
		raw := Record(context.Background(), repo, profile, id, "start", "")
		var r struct{ Status, Reason string }
		if err := json.Unmarshal(raw, &r); err != nil || r.Status != "failed" || r.Reason != "invalid_request" {
			t.Fatalf("%s: %v", raw, err)
		}
	}
	if _, err := os.Stat(filepath.Join(profile, "captures")); !os.IsNotExist(err) {
		t.Fatal(err)
	}
}

func TestCapturePreservesIndexModesOnEmulatedCheckout(t *testing.T) {
	repo, profile := t.TempDir(), t.TempDir()
	repoGit(t, repo, "init", "-q")
	repoGit(t, repo, "config", "core.fileMode", "false")
	repoGit(t, repo, "config", "core.symlinks", "false")
	for _, name := range []string{"run", "link", "plain"} {
		if err := os.WriteFile(filepath.Join(repo, name), []byte("target"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	repoGit(t, repo, "add", ".")
	oid := strings.TrimSpace(repoGit(t, repo, "rev-parse", ":link"))
	repoGit(t, repo, "update-index", "--cacheinfo", "120000,"+oid+",link")
	repoGit(t, repo, "update-index", "--chmod=+x", "run")
	repoGit(t, repo, "commit", "-qm", "fixture")
	if err := os.Chmod(filepath.Join(repo, "plain"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(repo, "run"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "link"), []byte("different target"), 0600); err != nil {
		t.Fatal(err)
	}
	s, err := save(context.Background(), repo, profile, "session", "start")
	if err != nil {
		t.Fatal(err)
	}
	// Compute Git's own staged tree only after the capture completed.
	repoGit(t, repo, "add", "-A")
	want := strings.TrimSpace(repoGit(t, repo, "write-tree"))
	if s.tree != want {
		t.Fatalf("capture tree %s, git tree %s", s.tree, want)
	}
}
