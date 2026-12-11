package capture

import (
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestTrustedCaptureFilters(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses POSIX filter commands")
	}
	repo, profile, config := t.TempDir(), t.TempDir(), t.TempDir()
	repoGit(t, repo, "init", "-q")
	write := func(path, data string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(data), 0700); err != nil {
			t.Fatal(err)
		}
	}
	system, global := filepath.Join(config, "system"), filepath.Join(config, "global")
	t.Setenv("GIT_CONFIG_SYSTEM", system)
	t.Setenv("GIT_CONFIG_GLOBAL", global)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "0")
	write(system, "[filter \"sys\"]\n clean = tr a-z A-Z\n required = true\n")
	write(global, "[include]\n path = filters\n")
	write(filepath.Join(config, "filters"), "[filter \"user\"]\n clean = tr a-z A-Z\n required = true\n")
	write(filepath.Join(repo, ".gitattributes"), "s.txt filter=sys\nu.txt filter=user\n")
	write(filepath.Join(repo, "s.txt"), "system\n")
	write(filepath.Join(repo, "u.txt"), "global\n")
	ctx := context.Background()
	s, err := save(ctx, repo, profile, "one", "start")
	if err != nil || !s.comparable {
		t.Fatal(s, err)
	}
	repoGit(t, repo, "add", "-A")
	if want := strings.TrimSpace(repoGit(t, repo, "write-tree")); s.tree != want {
		t.Fatalf("capture %s, staged %s", s.tree, want)
	}
	stores, _ := filepath.Glob(filepath.Join(profile, "captures", "*", "store.git"))
	if got := repoGit(t, stores[0], "show", s.tree+":u.txt"); got != "GLOBAL\n" {
		t.Fatal(got)
	}
	if got := repoGit(t, stores[0], "show", s.tree+":s.txt"); got != "SYSTEM\n" {
		t.Fatal(got)
	}
	// Local overrides must never reach git add, including a same-name filter.
	repoGit(t, repo, "config", "filter.user.clean", "exit 1")
	repeat, err := save(ctx, repo, profile, "one", "end")
	if err != nil || repeat.tree != s.tree || repeat.comparable {
		t.Fatal(repeat, err)
	}
	// This fake helper is available only on the caller's PATH.
	t.Setenv("PATH", config+string(os.PathListSeparator)+os.Getenv("PATH"))
	write(filepath.Join(config, "gx-missing-filter"), "#!/bin/sh\ncat\n")
	write(global, "[filter \"user\"]\n clean = gx-missing-filter\n required = true\n")
	write(filepath.Join(repo, "u.txt"), "changed\n")
	if _, err := save(ctx, repo, profile, "one", "end"); err == nil {
		t.Fatal("missing required filter accepted")
	}
	if got := strings.TrimSpace(repoGit(t, stores[0], "rev-parse", s.ref)); got != repeat.commit {
		t.Fatal("failed filter advanced ref", got)
	}
}

func TestCaptureGitLFS(t *testing.T) {
	ctx := context.Background()
	t.Run("installed", func(t *testing.T) {
		if err := filterGit(ctx, t.TempDir(), "lfs", "version").Run(); err != nil {
			t.Skip("Git LFS unavailable on the capture PATH")
		}
		checkLFSStorage(t, "[filter \"lfs\"]\n clean = git-lfs clean -- %f\n process = git-lfs filter-process\n required = true\n")
	})
	t.Run("clean filter fixture", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("uses a POSIX filter fixture")
		}
		oid := fmt.Sprintf("%x", sha256.Sum256([]byte("test content\n")))
		script := filepath.Join(t.TempDir(), "clean")
		body := fmt.Sprintf(`#!/bin/sh
set -eu
root=$(git config --get lfs.storage)
mkdir -p "$root/objects/%s/%s"
cat > "$root/objects/%s/%s/%s"
printf 'version https://git-lfs.github.com/spec/v1\noid sha256:%s\nsize 13\n'
`, oid[:2], oid[2:4], oid[:2], oid[2:4], oid, oid)
		if err := os.WriteFile(script, []byte(body), 0700); err != nil {
			t.Fatal(err)
		}
		checkLFSStorage(t, "[filter \"lfs\"]\n clean = "+script+"\n required = true\n")
	})
}

func checkLFSStorage(t *testing.T, config string) {
	t.Helper()
	ctx := context.Background()
	repo, profile := t.TempDir(), t.TempDir()
	repoGit(t, repo, "init", "-q")
	global := filepath.Join(t.TempDir(), "gitconfig")
	t.Setenv("GIT_CONFIG_GLOBAL", global)
	if err := os.WriteFile(global, []byte(config), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, ".gitattributes"), []byte("*.bin filter=lfs -text\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "asset.bin"), []byte("test content\n"), 0600); err != nil {
		t.Fatal(err)
	}
	s, err := save(ctx, repo, profile, "one", "start")
	if err != nil {
		t.Fatal(err)
	}
	stores, _ := filepath.Glob(filepath.Join(profile, "captures", "*", "store.git"))
	pointer := repoGit(t, stores[0], "show", s.tree+":asset.bin")
	_, rest, ok := strings.Cut(pointer, "\noid sha256:")
	oid, _, _ := strings.Cut(rest, "\n")
	if !ok || len(oid) != 64 {
		t.Fatal(pointer)
	}
	content, err := os.ReadFile(filepath.Join(stores[0], "lfs", "objects", oid[:2], oid[2:4], oid))
	if err != nil || string(content) != "test content\n" {
		t.Fatal(string(content), err)
	}
}

func TestCaptureFilterCancellation(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses POSIX filter commands")
	}
	repo, profile := t.TempDir(), t.TempDir()
	repoGit(t, repo, "init", "-q")
	cfg, ready, orphan := filepath.Join(t.TempDir(), "config"), filepath.Join(t.TempDir(), "ready"), filepath.Join(t.TempDir(), "orphan")
	script := filepath.Join(t.TempDir(), "filter")
	if err := os.WriteFile(script, []byte("#!/bin/sh\ntouch \""+ready+"\"\nsleep 1\ntouch \""+orphan+"\"\ncat\n"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GIT_CONFIG_GLOBAL", cfg)
	cmd := exec.Command("git", "config", "--file", cfg, "filter.slow.clean", script)
	if err := cmd.Run(); err != nil {
		t.Fatal(err)
	}
	for name, data := range map[string]string{".gitattributes": "*.txt filter=slow\n", "a.txt": "hi"} {
		if err := os.WriteFile(filepath.Join(repo, name), []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { _, err := save(ctx, repo, profile, "session", "start"); done <- err }()
	for {
		if _, err := os.Stat(ready); err == nil {
			break
		}
		select {
		case err := <-done:
			t.Fatalf("capture ended before filter started: %v", err)
		case <-time.After(10 * time.Millisecond):
		}
	}
	cancel()
	if err := <-done; err != context.Canceled {
		t.Fatal(err)
	}
	time.Sleep(1100 * time.Millisecond)
	if _, err := os.Stat(orphan); !os.IsNotExist(err) {
		t.Fatal("filter survived cancellation", err)
	}
}

func TestCaptureGlobalLineEndings(t *testing.T) {
	repo, profile := t.TempDir(), t.TempDir()
	repoGit(t, repo, "init", "-q")
	config := filepath.Join(t.TempDir(), "gitconfig")
	t.Setenv("GIT_CONFIG_GLOBAL", config)
	if err := os.WriteFile(config, []byte("[core]\n autocrlf = input\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "file"), []byte("a\r\n"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, local := range []bool{false, true} {
		if local {
			repoGit(t, repo, "config", "core.autocrlf", "false")
		}
		s, err := save(context.Background(), repo, profile, "session", "start")
		if err != nil || !s.comparable {
			t.Fatal(s, err)
		}
		repoGit(t, repo, "add", "--renormalize", ".")
		repoGit(t, repo, "add", "-A")
		if want := strings.TrimSpace(repoGit(t, repo, "write-tree")); s.tree != want {
			t.Fatalf("local override %t: capture %s, want %s", local, s.tree, want)
		}
	}
}

func TestCaptureUserAttributes(t *testing.T) {
	for _, configured := range []bool{false, true} {
		t.Run(fmt.Sprintf("configured=%t", configured), func(t *testing.T) {
			repo, profile, xdg := t.TempDir(), t.TempDir(), t.TempDir()
			t.Setenv("XDG_CONFIG_HOME", xdg)
			global := filepath.Join(t.TempDir(), "config")
			t.Setenv("GIT_CONFIG_GLOBAL", global)
			repoGit(t, repo, "init", "-q")
			attrs := filepath.Join(xdg, "git", "attributes")
			if configured {
				// Git interprets this relative path from the worktree root.
				attrs = filepath.Join(repo, "rules")
				repoGit(t, repo, "config", "--global", "core.attributesFile", "rules")
			}
			if err := os.MkdirAll(filepath.Dir(attrs), 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(attrs, []byte("*.txt text\n"), 0600); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(repo, "a.txt"), []byte("hello\r\n"), 0600); err != nil {
				t.Fatal(err)
			}
			s, err := save(context.Background(), repo, profile, "s", "start")
			if err != nil || !s.comparable {
				t.Fatal(s, err)
			}
			repoGit(t, repo, "add", "-A")
			if want := strings.TrimSpace(repoGit(t, repo, "write-tree")); s.tree != want {
				t.Fatalf("got %s, want %s", s.tree, want)
			}
			if got := repoGit(t, repo, "show", ":a.txt"); got != "hello\n" {
				t.Fatal(got)
			}
		})
	}
}
