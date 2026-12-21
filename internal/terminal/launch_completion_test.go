package terminal

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gx/internal/agent"
	"gx/internal/workspace"
)

func TestLaunchProfileColumns(t *testing.T) {
	home := t.TempDir()
	dir := filepath.Join(home, "agents", "reviewer")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "profile.json"), []byte(`{"description":"Review","model":"anthropic/claude-opus-4-7","effort":"high","tools":["read_file","grep_files"]}`), 0600); err != nil {
		t.Fatal(err)
	}
	term := Terminal{Storage: home, Repo: t.TempDir(), Agent: &agent.Agent{Workspace: &workspace.Workspace{DefaultEffort: "medium"}}, LaunchDefaults: LaunchDefaults{Model: "openai/gpt-5"}}
	rows := term.launchOptions()
	if len(rows) != 3 || rows[0].name != "main" || rows[0].description != "gpt-5     medium  all tools" || rows[2].description != "opus 4-7  high    custom" {
		t.Fatalf("%+v", rows)
	}
	term.LaunchDefaults.Effort = "auto"
	for _, row := range term.launchOptions() {
		if !strings.Contains(row.description, "default") {
			t.Fatal(row)
		}
	}
	term.LaunchDefaults.Effort = "long\x1b[1m-effort-name"
	for _, row := range term.launchOptions() {
		if strings.Contains(row.description, "\x1b") || !strings.Contains(row.description, `long\x1b`) || strings.Contains(row.description, "name") {
			t.Fatal(row)
		}
	}
}
