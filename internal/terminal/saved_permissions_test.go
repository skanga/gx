package terminal

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"gx/internal/agent"
	"gx/internal/model"
	"gx/internal/permissions"
	"gx/internal/session"
	"gx/internal/syntax"
	"gx/internal/testutil"
	"gx/internal/workspace"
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
	fields := term.permissionFields(term.configuredPermissionFields())
	if !slices.Contains(fields, statusField{"Saved rules", "1"}) || !slices.Contains(fields, statusField{"", `1 allow shell.run\x0a\x1b touch conv-allowed`}) {
		t.Fatalf("resumed permissions panel: %q", fields)
	}
	term.command("/permissions")
	if !strings.Contains(out.String(), "Saved rules: 1\n  1 allow shell.run\\x0a\\x1b touch conv-allowed\n") {
		t.Fatalf("permissions output %q", out.String())
	}
}

func TestPermissionsPanel(t *testing.T) {
	root, repo := t.TempDir(), t.TempDir()
	const pattern = "npm run build -- --filter=packages/terminal/renderer/wrapping"
	if err := os.WriteFile(filepath.Join(root, "settings.json"), []byte(`{"permission":{"edit":"deny","bash":{"`+pattern+`":"allow"}}}`), 0600); err != nil {
		t.Fatal(err)
	}
	s := session.NewEphemeral(repo)
	defer s.Close()
	term := Terminal{Storage: root, Repo: repo, Agent: &agent.Agent{Session: s, Mode: "auto"}}
	got := term.permissionFields(term.configuredPermissionFields())
	want := []statusField{
		{"Mode", "auto"}, {"Configured rules", "2"}, {"", "deny edit → *"}, {"", "allow bash → " + pattern},
		{"Session grants", "none"}, {"Saved rules", "none"},
		{"Change mode", "/permissions ask, auto, full-access, or reset"},
		{"Remember", "/permissions remember allow|deny <tool-name> <arguments-json>"},
		{"Revoke", "/permissions revoke <rule-id>"},
	}
	if !slices.Equal(got, want) {
		t.Fatalf("panel: %q", got)
	}
	rows := statusPanelRows(got, 50, syntax.Palette{})
	for _, line := range rows {
		if blockWidth(line) > 50 {
			t.Fatalf("row too wide: %q", line)
		}
	}
	if !strings.HasPrefix(rows[3], "    • allow bash") || len(rows[4]) < 7 || rows[4][:6] != "      " || rows[4][6] == ' ' {
		t.Fatalf("wrapped rows: %q", rows)
	}
	grants := permissions.Offers(repo, &workspace.Action{Call: model.Call{Name: "write_file"}, Target: filepath.Join(repo, "note.txt")})
	want = []statusField{{"Session grants", "4"}, {"", "edit → **"}, {"", "read → **"}, {"", "glob → **"}, {"", "grep → **"}}
	if fields := grantFields(repo, grants); !slices.Equal(fields, want) {
		t.Fatalf("grants: %q", fields)
	}
}

func TestPermissionsPanelScroll(t *testing.T) {
	var out bytes.Buffer
	s := session.NewEphemeral(t.TempDir())
	defer s.Close()
	term := Terminal{Agent: &agent.Agent{Session: s, Mode: "ask"}, Out: &out, raw: true, Host: &HostTerminal{Size: func() (int, int) { return 80, 14 }}}
	fields := term.permissionFields([]statusField{{"Configured rules", "none"}})
	if offset := term.drawStatus("Permissions", fields, 0); offset != 0 || !strings.Contains(term.frame, "Mode") || strings.Contains(term.frame, "Revoke") || !strings.Contains(term.frame, "↑↓ scroll") {
		t.Fatalf("first page %q", term.frame)
	}
	last := term.drawStatus("Permissions", fields, 30)
	if last <= 0 || !strings.Contains(term.frame, "Revoke") || strings.Contains(term.frame, "Mode") {
		t.Fatalf("last page %q", term.frame)
	}
	if term.drawStatus("Permissions", fields, last+1) != last {
		t.Fatal("scrolled past last row")
	}
	term.hide()
	if term.frame != "" {
		t.Fatalf("panel after close %q", term.frame)
	}
}
