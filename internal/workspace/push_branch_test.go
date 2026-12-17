package workspace

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDirectPushBranch(t *testing.T) {
	for _, cmd := range []string{"git push origin feature/media-ui", "git push -u origin 'feature/media-ui'", `git push origin "feature/media-ui"`} {
		if got := directPushBranch(cmd); got != "feature/media-ui" {
			t.Errorf("%q: %q", cmd, got)
		}
	}
	for _, cmd := range []string{
		"rtk git push origin main", "git push origin HEAD", "git push origin $BRANCH", `git push origin "${BRANCH}"`,
		"git push origin \x60current-branch\x60", "git push origin $(current-branch)", "git push origin feature/*",
		"git push origin main && printf done", "git push origin main # other", "git push origin #main",
		"git push origin other # main", "git push origin main 2>&1", "git push origin main\r", "git push origin -f",
	} {
		if got := directPushBranch(cmd); got != "" {
			t.Errorf("%q: %q", cmd, got)
		}
	}
}

func TestProvenPushBranch(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	repo := filepath.Join(base, "repo")
	cwd := filepath.Join(repo, "src", "nested")
	dir := filepath.Join(repo, ".git")
	for _, path := range []string{cwd, dir} {
		if err := os.MkdirAll(path, 0700); err != nil {
			t.Fatal(err)
		}
	}
	write := func(path, data string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	a := Action{Target: cwd, shell: ShellRun{Action: "run", Command: "git push origin main"}}
	check := func(want string) {
		t.Helper()
		if got := a.ProvenPushBranch(); got != want {
			t.Errorf("got %q want %q", got, want)
		}
	}
	head := filepath.Join(dir, "HEAD")
	for _, data := range []string{"ref: refs/tags/main", "ref: refs/heads/other", "0123456789abcdef", "ref: refs/heads/main" + strings.Repeat(" ", 4096)} {
		write(head, data)
		check("")
	}
	for _, branch := range []string{strings.Repeat("x", 256), "bad\x1b[31m"} {
		a.shell.Command = "git push origin '" + branch + "'"
		write(head, "ref: refs/heads/"+branch+"\n")
		check("")
	}
	a.shell.Command = "git push origin main"
	write(head, "ref: refs/heads/main\n")
	check("main")
	marker := filepath.Join(cwd, ".git")
	write(marker, "invalid")
	check("")
	write(marker, "gitdir: ../../.git\n")
	check("main")
	if err := os.Remove(marker); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(dir, marker); err == nil {
		check("")
		if err := os.Remove(marker); err != nil {
			t.Fatal(err)
		}
		write(filepath.Join(base, "linked"), "ref: refs/heads/main")
		if err := os.Remove(head); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(filepath.Join(base, "linked"), head); err != nil {
			t.Fatal(err)
		}
		check("")
	}
}
