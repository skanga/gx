package filetree

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestSandboxExcludes(t *testing.T) {
	root, home := t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", home)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	git := func(args ...string) {
		t.Helper()
		c := exec.Command("git", args...)
		c.Dir = root
		if b, err := c.CombinedOutput(); err != nil {
			t.Fatalf("%s: %v", b, err)
		}
	}
	write := func(p, s string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(p), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(s), 0600); err != nil {
			t.Fatal(err)
		}
	}
	git("init", "-q")
	write(filepath.Join(root, ".git", "info", "exclude"), "!keep.log")
	write(filepath.Join(home, "git", "ignore"), "*.log")
	check := func(want string, available bool) {
		t.Helper()
		text, ok := SandboxExcludes(context.Background(), root, func(rel string) bool { return rel == "project-rules" })
		if ok != available || text != want {
			t.Fatalf("available=%v text length=%d", ok, len(text))
		}
	}
	check("*.log\n!keep.log\n", true)
	write(filepath.Join(root, "project-rules"), "generated\n")
	git("config", "core.excludesFile", "project-rules")
	check("generated\n!keep.log\n", true)
	git("config", "core.excludesFile", filepath.Join(home, "private"))
	write(filepath.Join(home, "private"), "private material")
	check("", false)
	git("config", "--unset", "core.excludesFile")
	write(filepath.Join(home, "git", "ignore"), strings.Repeat("x", (1<<20)+1))
	check("", false)
}
