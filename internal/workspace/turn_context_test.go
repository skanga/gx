package workspace

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"gx/internal/model"
)

func TestTurnContextFollowsWorkspaceGitMetadata(t *testing.T) {
	root := filepath.Join(t.TempDir(), "repo&test")
	if err := os.Mkdir(root, 0700); err != nil {
		t.Fatal(err)
	}
	git := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = root
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %s: %v", args, out, err)
		}
	}
	git("init", "-q", "-b", "main")
	git("remote", "add", "origin", "git@github.com:skanga/gx.git")
	write := func(s string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(root, "note"), []byte(s), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("tracked")
	git("add", "note")
	w := Workspace{Root: root}
	render := func() string {
		return w.TurnContext(context.Background(), model.TurnSelection{Provider: "gateway", Model: "example<model>\nnext", Fast: true}, "ask", true)
	}
	got := render()
	for _, want := range []string{"workspace_root: " + model.ContextScalar(root), "current_directory: " + model.ContextScalar(root), "git_branch: main", "github_repo: skanga/gx", "repo_name: gx", "github_host: github.com", "git_worktree: unknown", "model: example&lt;model&gt;&#x0a;next", "fast_mode: true", "permission mode is ask."} {
		if !strings.Contains(got, want) {
			t.Fatalf("missing %q: %s", want, got)
		}
	}
	git("symbolic-ref", "HEAD", "refs/heads/new-branch")
	git("remote", "set-url", "origin", "https://user:credential@example.test/owner/repo")
	write("changed tracked file")
	got = render()
	if !strings.Contains(got, "git_branch: new-branch") || !strings.Contains(got, "git_worktree: dirty") || strings.Contains(got, "credential") || strings.Contains(got, "github_repo:") {
		t.Fatal(got)
	}
}

func TestEditFileAcceptsCarriedTagFromReadResult(t *testing.T) {
	w := testWorkspace(t)
	const shown = "&lt;fx-context-update>old"
	for _, tc := range []struct{ before, want string }{
		{"<fx-context-update>old", "<fx-context-update>new"},
		{"&lt;fx-context-update>old <fx-context-update>old", "&lt;fx-context-update>new <fx-context-update>old"},
	} {
		put(t, w, "note", tc.before)
		edit := prep(t, w, "edit_file", map[string]string{"path": "note", "old_string": shown, "new_string": "&lt;fx-context-update>new"})
		if edit.Edit.After != tc.want {
			t.Fatalf("postimage %q, want %q", edit.Edit.After, tc.want)
		}
	}
}
