package terminal

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gx/internal/agent"
	"gx/internal/session"
	"gx/internal/testutil"
)

func TestPermissionsDisplaysResumedRules(t *testing.T) {
	root, repo := t.TempDir(), t.TempDir()
	id := testutil.CopyLegacySession(t, root, repo)
	data, err := os.ReadFile("../../testdata/legacy-command-rules/permissions.json")
	if err != nil {
		t.Fatal(err)
	}
	// Rule display names can contain untrusted command text.
	data = bytes.Replace(data, []byte("shell.run touch"), []byte(`shell.run\n\u001b touch`), 1)
	if err := os.WriteFile(filepath.Join(root, "sessions", id, "permissions.json"), data, 0600); err != nil {
		t.Fatal(err)
	}
	s, err := session.OpenStoredID(root, repo, id)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var out bytes.Buffer
	term := Terminal{Storage: root, Repo: repo, Agent: &agent.Agent{Session: s, Mode: "ask"}, Out: &out}
	term.command("/permissions")
	if !strings.Contains(out.String(), "Saved rules: 1\n  1 allow shell.run\\x0a\\x1b touch conv-allowed\n") {
		t.Fatalf("permissions output %q", out.String())
	}
}
