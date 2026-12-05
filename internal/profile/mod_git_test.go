package profile

import (
	"context"
	"errors"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestModSourceRefs(t *testing.T) {
	for _, item := range []struct {
		arg, url, ref string
		git, invalid  bool
	}{
		{"./pack@one", "", "", false, false},
		{"http://example.test/pack", "", "", false, false},
		{"git@example.test:pack@v1", "git@example.test:pack", "v1", true, false},
		{"ssh://git@example.test/group/pack", "ssh://git@example.test/group/pack", "", true, false},
		{"file:///tmp/a@b/pack", "file:///tmp/a@b/pack", "", true, false},
		{"https://example.test/pack@-b", "", "", true, true},
		{"https://example.test/pack@", "", "", true, true},
	} {
		src, git, err := parseModSource(item.arg)
		if git != item.git || (err != nil) != item.invalid {
			t.Fatalf("%s: %v %v", item.arg, git, err)
		}
		if !git || err != nil {
			continue
		}
		if *src.Source != item.url || src.Pinned != (item.ref != "") || src.Ref != nil && *src.Ref != item.ref {
			t.Fatal(item.arg, src)
		}
	}
}

func TestGitModInstallRecordsRef(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git unavailable")
	}
	dir := t.TempDir()
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	git := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", dir, "-c", "core.hooksPath=" + os.DevNull, "-c", "user.name=Test", "-c", "user.email=test@example.test"}, args...)...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("%v: %v %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	git("init", "-q")
	commit := func(version string) string {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, "mod.json"), []byte(`{"name":"demo","version":"`+version+`"}`), 0600); err != nil {
			t.Fatal(err)
		}
		git("add", "mod.json")
		git("commit", "-qm", version)
		return git("rev-parse", "HEAD")
	}
	old := commit("1")
	git("tag", "v1")
	head := commit("2")
	path := filepath.ToSlash(dir)
	if runtime.GOOS == "windows" {
		path = "/" + path
	}
	u := url.URL{Scheme: "file", Path: path}
	source := u.String()
	for _, item := range []struct{ ref, commit, version string }{{"", head, "2"}, {"v1", old, "1"}, {old, old, "1"}} {
		home := t.TempDir()
		if err := os.WriteFile(filepath.Join(home, "settings.json"), []byte(`{"experimental":{"mods":true}}`), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(dir, filepath.Join(home, "probe")); err != nil {
			t.Skip(err)
		}
		arg := source
		if item.ref != "" {
			arg += "@" + item.ref
		}
		_, err := InstallMod(context.Background(), home, arg, func(s ModShow) error {
			if s.Commit == nil || *s.Commit != item.commit {
				t.Fatal("preview commit", s.Commit)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		s, err := ShowMod(home, "demo")
		if err != nil || s.Status != "on" || s.Version == nil || *s.Version != item.version || s.Commit == nil || *s.Commit != item.commit || s.Source == nil || *s.Source != source || s.Pinned != (item.ref != "") || s.Ref != nil && *s.Ref != item.ref {
			t.Fatal(s, err)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	s, _, _ := parseModSource(source)
	if err := fetchMod(ctx, filepath.Join(t.TempDir(), "mod"), &s); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}
