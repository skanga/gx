package capture

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"testing"
)

func repoGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-c", "user.name=Test", "-c", "user.email=test@fixture.invalid", "-c", "commit.gpgSign=false"}, args...)...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v: %s", args, err, out)
	}
	return string(out)
}

func TestGitInventory(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	repoGit(t, root, "init", "-q")
	put := func(path, body string) {
		t.Helper()
		full := filepath.Join(root, path)
		if err := os.MkdirAll(filepath.Dir(full), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	put(".env.example", "public")
	put(".gitignore", "ignored\n")
	put("deleted", "old")
	put("sparse", "sparse")
	put("sub/source", "original")
	repoGit(t, root, "add", ".")
	repoGit(t, root, "commit", "-qm", "fixture")
	put(".env", "secret")
	put("src/key.txt", "-----BEGIN OPENSSH PRIVATE KEY-----")
	put("ignored", "ignored")
	put("profile[1]/data", "session")
	put("profile[1]/tracked", "session")
	put("test.txt", "new")
	repoGit(t, root, "add", "--", ".env", "profile[1]/tracked")
	repoGit(t, root, "update-index", "--skip-worktree", "sparse")
	for _, p := range []string{"sparse", "deleted"} {
		if err := os.Remove(filepath.Join(root, p)); err != nil {
			t.Fatal(err)
		}
	}
	index := filepath.Join(root, ".git", "index")
	before, err := os.ReadFile(index)
	if err != nil {
		t.Fatal(err)
	}
	refs := repoGit(t, root, "for-each-ref")
	ctx := context.Background()
	t.Setenv("GIT_INDEX_FILE", filepath.Join(root, "ignored-index"))
	t.Setenv("GIT_DIR", filepath.Join(root, "unrelated"))
	r, err := discover(ctx, filepath.Join(root, "sub"), filepath.Join(root, "profile[1]"))
	if err != nil || r.workTree != root || r.profilePath != "profile[1]" {
		t.Fatal(r, err)
	}
	entries, err := r.candidates(ctx)
	if err != nil {
		t.Fatal(err)
	}
	selected, err := selectPaths(entries, nil, maxUntrackedBytes, maxUntrackedFiles)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(selected.read, []string{".env.example", ".gitignore", "sub/source", "test.txt"}) || !slices.Equal(selected.excluded, []exclusion{{".env", "sensitive"}, {"profile[1]", "sensitive"}, {"src/key.txt", "sensitive"}}) || !slices.Equal(selected.keepIndex, []string{"sparse"}) || !slices.Equal(selected.remove, []string{".env", "deleted"}) {
		t.Fatalf("%+v", selected)
	}
	after, err := os.ReadFile(index)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatal("index changed", err)
	}
	got, err := git(ctx, root, "for-each-ref")
	if err != nil || string(got) != refs {
		t.Fatal("refs changed", err)
	}
}

func TestRepositoryBoundaries(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	root := filepath.Join(dir, "repo")
	if err := os.Mkdir(root, 0700); err != nil {
		t.Fatal(err)
	}
	repoGit(t, root, "init", "-q")
	repoGit(t, root, "commit", "--allow-empty", "-qm", "fixture")
	linked := filepath.Join(dir, "linked")
	repoGit(t, root, "worktree", "add", "--detach", linked)
	r, err := discover(ctx, linked, "")
	if err != nil || r.workTree != linked || r.gitDir == r.commonDir || r.commonDir != filepath.Join(root, ".git") {
		t.Fatal(r, err)
	}
	if _, err := discover(ctx, root, root); !errors.Is(err, errPrivateRoot) {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" {
		fake := filepath.Join(dir, "fake")
		if err := os.Mkdir(fake, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(filepath.Join(root, ".git"), filepath.Join(fake, ".git")); err != nil {
			t.Fatal(err)
		}
		if _, err := discover(ctx, fake, ""); !errors.Is(err, errForeignDir) {
			t.Fatal(err)
		}
	}
	t.Setenv("HOME", root)
	t.Setenv("USERPROFILE", root)
	if _, err := discover(ctx, root, ""); !errors.Is(err, errPrivateRoot) {
		t.Fatal(err)
	}
}

func TestDiscoveryWithNewlineInRepositoryPath(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows forbids LF in directory names")
	}
	root := filepath.Join(t.TempDir(), "repo\npart")
	sub := filepath.Join(root, "sub")
	if err := os.MkdirAll(sub, 0700); err != nil {
		t.Fatal(err)
	}
	repoGit(t, root, "init", "-q")
	r, err := discover(context.Background(), sub, t.TempDir())
	want, resolveErr := filepath.EvalSymlinks(root)
	if err != nil || resolveErr != nil || r.workTree != want || r.gitDir != filepath.Join(want, ".git") || r.commonDir != r.gitDir {
		t.Fatal(r, err, resolveErr)
	}
}
