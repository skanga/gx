package capture

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"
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
	for _, scope := range []string{"--local", "--global"} {
		t.Run(scope, func(t *testing.T) {
			repo, profile := t.TempDir(), t.TempDir()
			t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(t.TempDir(), "gitconfig"))
			repoGit(t, repo, "init", "-q")
			if scope == "--global" {
				// git init records the filesystem probes locally on some platforms.
				for _, key := range []string{"core.filemode", "core.symlinks"} {
					cmd := exec.Command("git", "config", "--local", "--unset-all", key)
					cmd.Dir = repo
					if err := cmd.Run(); err != nil {
						var exit *exec.ExitError
						if !errors.As(err, &exit) || exit.ExitCode() != 5 {
							t.Fatal(err)
						}
					}
				}
			}
			repoGit(t, repo, "config", scope, "core.fileMode", "false")
			repoGit(t, repo, "config", scope, "core.symlinks", "false")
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
		})
	}
}

func TestCaptureGitContentConversions(t *testing.T) {
	for _, autocrlf := range []string{"input", "true", "false"} {
		t.Run(autocrlf, func(t *testing.T) {
			repo, profile := t.TempDir(), t.TempDir()
			repoGit(t, repo, "init", "-q")
			put := func(name, body string) {
				t.Helper()
				if err := os.WriteFile(filepath.Join(repo, name), []byte(body), 0600); err != nil {
					t.Fatal(err)
				}
			}
			repoGit(t, repo, "config", "core.autocrlf", "false")
			put("old.txt", "committed\r\n")
			put("changed.txt", "original\n")
			repoGit(t, repo, "add", ".")
			repoGit(t, repo, "commit", "-qm", "fixture")
			repoGit(t, repo, "config", "core.autocrlf", autocrlf)
			put("old.txt", "still CRLF\r\n")
			put("changed.txt", "new\r\ntext\r\n")
			put("new", "untracked\r\n")
			put("binary", "A\x00\r\n")
			put("force.lf", "force\r\n")
			put("keep.raw", "raw\r\n")
			put(".gitattributes", "*.lf text eol=lf\n*.raw -text\n")
			before, err := os.ReadFile(filepath.Join(repo, ".git", "index"))
			if err != nil {
				t.Fatal(err)
			}
			s, err := save(context.Background(), repo, profile, "test", "start")
			if err != nil {
				t.Fatal(err)
			}
			after, err := os.ReadFile(filepath.Join(repo, ".git", "index"))
			if err != nil || !bytes.Equal(before, after) {
				t.Fatal("source index changed", err)
			}
			repoGit(t, repo, "add", "-A")
			want := strings.TrimSpace(repoGit(t, repo, "write-tree"))
			if s.tree != want || !s.comparable {
				t.Fatalf("capture %s comparable=%t, git %s", s.tree, s.comparable, want)
			}
		})
	}
}

func TestIgnoredAttributesApplyWithoutEnteringCapture(t *testing.T) {
	repo, profile := t.TempDir(), t.TempDir()
	repoGit(t, repo, "init", "-q")
	if err := os.Mkdir(filepath.Join(repo, "sub"), 0700); err != nil {
		t.Fatal(err)
	}
	for name, data := range map[string]string{".gitignore": ".gitattributes\n", "sub/.gitattributes": "*.txt text eol=lf\n", "sub/data.txt": "one\r\ntwo\r\n"} {
		if err := os.WriteFile(filepath.Join(repo, filepath.FromSlash(name)), []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	s, err := save(context.Background(), repo, profile, "test", "start")
	if err != nil {
		t.Fatal(err)
	}
	repoGit(t, repo, "add", "-A")
	want := strings.TrimSpace(repoGit(t, repo, "write-tree"))
	if !s.comparable || s.tree != want {
		t.Fatalf("capture %s comparable=%t, git %s", s.tree, s.comparable, want)
	}
}

func TestFailedConversionPreservesRef(t *testing.T) {
	repo, profile := t.TempDir(), t.TempDir()
	repoGit(t, repo, "init", "-q")
	if err := os.WriteFile(filepath.Join(repo, ".gitattributes"), []byte("*.txt text\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "a.txt"), []byte("abc\r\n"), 0600); err != nil {
		t.Fatal(err)
	}
	s, err := save(context.Background(), repo, profile, "test", "start")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, ".gitattributes"), []byte("*.txt working-tree-encoding=GX-INVALID-CODEC\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := save(context.Background(), repo, profile, "test", "end"); err == nil {
		t.Fatal("accepted invalid encoding")
	}
	stores, err := filepath.Glob(filepath.Join(profile, "captures", "*", "store.git"))
	if err != nil || len(stores) != 1 {
		t.Fatal(stores, err)
	}
	if tip := strings.TrimSpace(repoGit(t, stores[0], "rev-parse", s.ref)); tip != s.commit {
		t.Fatal(tip)
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(stores[0]), conversionScratch)); !os.IsNotExist(err) {
		t.Fatal("scratch cleanup", err)
	}
}

func TestCaptureIgnoresRepositoryFilterCommands(t *testing.T) {
	repo, profile := t.TempDir(), t.TempDir()
	repoGit(t, repo, "init", "-q")
	// The sentinel is relative to Git's working directory. A required filter
	// exiting unsuccessfully would also make capture fail if invoked.
	repoGit(t, repo, "config", "filter.fixture.clean", "echo ran > filter-ran; exit 1")
	repoGit(t, repo, "config", "filter.fixture.required", "true")
	for name, data := range map[string]string{".gitattributes": "*.txt text filter=fixture\n", "a.txt": "text\r\n"} {
		if err := os.WriteFile(filepath.Join(repo, name), []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	s, err := save(context.Background(), repo, profile, "test", "start")
	if err != nil || s.comparable {
		t.Fatal(s, err)
	}
	stores, err := filepath.Glob(filepath.Join(profile, "captures", "*", "store.git"))
	if err != nil || len(stores) != 1 {
		t.Fatal(stores, err)
	}
	repoGit(t, stores[0], "config", "filter.fixture.clean", "exit 1")
	repoGit(t, stores[0], "config", "filter.fixture.required", "true")
	if _, err := save(context.Background(), repo, profile, "test", "end"); err != nil {
		t.Fatal(err)
	}
	if got := repoGit(t, stores[0], "show", s.tree+":a.txt"); got != "text\n" {
		t.Fatal(got)
	}
	if _, err := os.Stat(filepath.Join(repo, "filter-ran")); !os.IsNotExist(err) {
		t.Fatal(err)
	}
}

func TestCaptureBudgetFollowsWorktreeAcrossSessions(t *testing.T) {
	root, profile := t.TempDir(), t.TempDir()
	repoGit(t, root, "init", "-q")
	ctx := context.Background()
	r, err := discover(ctx, root, profile)
	if err != nil {
		t.Fatal(err)
	}
	store := filepath.Join(profile, "captures", captureKey(r.commonDir), "store.git")
	key := captureKey(r.gitDir)
	started := time.Now()
	check := func(key string, first, missing bool) {
		t.Helper()
		routine := started.Add(2 * time.Second)
		got, newStore, err := captureDeadline(ctx, store, key, routine, started)
		want := routine
		if first {
			want = started.Add(10 * time.Second)
		}
		if err != nil || !got.Equal(want) || newStore != missing {
			t.Fatalf("deadline %v, new store %t, err %v; want %v, %t", got, newStore, err, want, missing)
		}
	}
	check(key, true, true)
	// A first snapshot can be an end capture after an interrupted start.
	s, err := save(ctx, root, profile, "one", "end")
	if err != nil {
		t.Fatal(err)
	}
	repoGit(t, store, "pack-refs", "--all")
	check(key, false, false)
	check(captureKey("another worktree"), true, false)
	if _, err := save(ctx, root, profile, "two", "start"); err != nil {
		t.Fatal(err)
	}
	repoGit(t, store, "update-ref", "-d", s.ref)
	check(key, false, false)
	repoGit(t, store, "update-ref", "-d", "refs/gx/sessions/"+captureKey("two")+"/"+key)
	check(key, true, false)
}

func TestSlowFirstEndAndRepeatStart(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses a POSIX git wrapper")
	}
	root, profile, bin := t.TempDir(), t.TempDir(), t.TempDir()
	repoGit(t, root, "init", "-q")
	gitPath, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("GX_FIXTURE_GIT", gitPath)
	const wrapper = `#!/bin/sh
case " $* " in
    *" ls-files -t --stage "*) sleep 3 ;;
esac
exec "$GX_FIXTURE_GIT" "$@"
`
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte(wrapper), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	for _, tt := range []struct{ session, phase, status, reason string }{
		{"first", "end", "complete", ""},
		{"second", "start", "unavailable", "timeout"},
	} {
		raw := Record(context.Background(), root, profile, tt.session, tt.phase, "")
		var got struct{ Status, Reason string }
		if err := json.Unmarshal(raw, &got); err != nil || got.Status != tt.status || got.Reason != tt.reason {
			t.Fatalf("%s: %s (%v)", tt.phase, raw, err)
		}
	}
}

func TestCaptureSkipsBusyMaintenance(t *testing.T) {
	root, profile := t.TempDir(), t.TempDir()
	repoGit(t, root, "init", "-q")
	ctx := context.Background()
	if _, err := save(ctx, root, profile, "one", "start"); err != nil {
		t.Fatal(err)
	}
	stores, err := filepath.Glob(filepath.Join(profile, "captures", "*", "store.git"))
	if err != nil || len(stores) != 1 {
		t.Fatal(stores, err)
	}
	base := filepath.Dir(stores[0])
	release, err := lockForMaintenance(base)
	if err != nil {
		t.Fatal(err)
	}
	func() {
		defer release()
		// The caller's deadline distinguishes a quick maintenance skip from
		// a regular capture waiting out the whole budget.
		ctx, cancel := context.WithTimeout(ctx, 1500*time.Millisecond)
		defer cancel()
		raw := Record(ctx, root, profile, "one", "end", "")
		var got struct{ Status, Reason string }
		if err := json.Unmarshal(raw, &got); err != nil || got.Status != "unavailable" || got.Reason != "capture_locked" || ctx.Err() != nil {
			t.Fatalf("%s (%v)", raw, err)
		}
	}()
	if fifo, err := exec.LookPath("mkfifo"); err == nil && runtime.GOOS != "windows" {
		marker := filepath.Join(base, "maintenance.lock")
		if err := os.Remove(marker); err != nil {
			t.Fatal(err)
		}
		if err := exec.Command(fifo, marker).Run(); err != nil {
			t.Fatal(err)
		}
		hold, err := lockStore(ctx, base)
		if err != nil {
			t.Fatal(err)
		}
		// Opening the probe on a pipe must return even without a writer.
		probeCtx, cancel := context.WithTimeout(ctx, time.Second)
		unblock := time.AfterFunc(time.Second, func() {
			if f, err := os.OpenFile(marker, os.O_RDWR, 0); err == nil {
				f.Close()
			}
		})
		probe, err := lockStore(probeCtx, base)
		unblock.Stop()
		cancel()
		hold.Close()
		if err == nil {
			probe.Close()
			t.Fatal("accepted a nonregular lock")
		}
		if !errors.Is(err, syscall.EINVAL) {
			t.Fatalf("lock probe: %v", err)
		}
		if err := os.Remove(marker); err != nil {
			t.Fatal(err)
		}
	}
	// An ordinary capture can hold the lock longer than maintenance's
	// grace period and the next turn should still be able to acquire it.
	hold, err := lockStore(ctx, base)
	if err != nil {
		t.Fatal(err)
	}
	timer := time.AfterFunc(450*time.Millisecond, func() { hold.Close() })
	defer timer.Stop()
	if _, err := save(ctx, root, profile, "two", "start"); err != nil {
		t.Fatal(err)
	}
}

func TestAutocrlfOnlyStartsGitConversionForCRLF(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the Git invocation recorder uses a POSIX shell")
	}
	repo, profile, bin := t.TempDir(), t.TempDir(), t.TempDir()
	repoGit(t, repo, "init", "-q")
	repoGit(t, repo, "config", "core.autocrlf", "input")
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("GX_FIXTURE_GIT", realGit)
	marker := filepath.Join(bin, "converted")
	t.Setenv("GX_FIXTURE_MARK", marker)
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte(`#!/bin/sh
case " $* " in
    *" init "*"conversion.tmp/"*) : > "$GX_FIXTURE_MARK" ;;
esac
exec "$GX_FIXTURE_GIT" "$@"
`), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	for _, hasCRLF := range []bool{false, true} {
		text := "line\n"
		if hasCRLF {
			text = "another\r\n"
		}
		if err := os.WriteFile(filepath.Join(repo, "file"), []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
		snap, err := save(context.Background(), repo, profile, "one", "end")
		if err != nil {
			t.Fatal(err)
		}
		_, err = os.Stat(marker)
		if hasCRLF && err != nil || !hasCRLF && !os.IsNotExist(err) {
			t.Fatal("conversion", hasCRLF, err)
		}
		repoGit(t, repo, "add", "-A")
		if want := strings.TrimSpace(repoGit(t, repo, "write-tree")); want != snap.tree {
			t.Fatal(snap.tree, want)
		}
	}
}
