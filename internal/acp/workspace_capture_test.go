package acp

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"gx/internal/agent"
	"gx/internal/session"
	"gx/internal/workspace"
)

// Ports fx's two-turn ACP workspace capture fixture through session/prompt.
func TestEditorWorkspaceCapturesFollowTurnBoundaries(t *testing.T) {
	root, profile := t.TempDir(), t.TempDir()
	git := func(args ...string) string {
		t.Helper()
		c := exec.Command("git", args...)
		c.Dir = root
		out, err := c.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	git("init", "-q")
	git("-c", "user.name=Test", "-c", "user.email=test@example.invalid", "-c", "commit.gpgSign=false", "commit", "-qm", "base", "--allow-empty")
	head := git("rev-parse", "HEAD")
	w, err := workspace.Open(root, "")
	if err != nil {
		t.Fatal(err)
	}
	ss, err := session.Open(profile, root, false)
	if err != nil {
		t.Fatal(err)
	}
	defer ss.Close()
	if err := os.WriteFile(filepath.Join(profile, "settings.json"), []byte(`{"experimental":{"workspace_capture":true}}`), 0600); err != nil {
		t.Fatal(err)
	}
	var wire bytes.Buffer
	s := server{initialized: true, notices: true, out: json.NewEncoder(&wire), active: &active{a: &agent.Agent{HookSurface: "acp", Profile: profile, Session: ss, Workspace: w, Provider: &compactEditorProvider{}, Mode: "auto"}}}
	for _, text := range []string{"one", "two"} {
		if err := os.WriteFile(filepath.Join(root, "draft"), []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
		result, issue := editorTestPrompt(t, &s, &wire, text)
		if issue != nil || result.StopReason != "end_turn" {
			t.Fatal(result, issue)
		}
	}
	d, err := session.Inspect(profile, root, ss.ID(), 0)
	if err != nil || len(d.History) != 2 {
		t.Fatal(d, err)
	}
	store, err := filepath.Glob(filepath.Join(profile, "captures", "*", "store.git"))
	if err != nil || len(store) != 1 {
		t.Fatal(store, err)
	}
	var previous string
	for _, turn := range d.History {
		if turn.Execution == nil || len(turn.Execution.WorkspaceCaptures) != 2 {
			t.Fatal(turn)
		}
		for i, raw := range turn.Execution.WorkspaceCaptures {
			var r struct{ Phase, Head, Commit, Status string }
			if err := json.Unmarshal(raw, &r); err != nil {
				t.Fatal(err)
			}
			if r.Head != head || r.Status != "complete" || r.Phase != []string{"start", "end"}[i] {
				t.Fatalf("%s", raw)
			}
			if got := git("--git-dir", store[0], "show", r.Commit+":draft"); got != turn.User.Text {
				t.Fatal(got, turn.User.Text)
			}
			if previous != "" && git("--git-dir", store[0], "rev-parse", r.Commit+"^") != previous {
				t.Fatal("disconnected capture history")
			}
			previous = r.Commit
		}
	}
}
