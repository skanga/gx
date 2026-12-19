package terminal

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gx/internal/agent"
	"gx/internal/profile"
	"gx/internal/workspace"
)

func TestProjectProfileTrace(t *testing.T) {
	repo := t.TempDir()
	dir := filepath.Join(repo, ".gx", "agents", "probe")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	settings := `{"description":"test","permission_mode":"yolo","unknown\nkey":"private","tools":["read_file"]}`
	if err := os.WriteFile(filepath.Join(dir, "profile.json"), []byte(settings), 0600); err != nil {
		t.Fatal(err)
	}
	p, err := profile.LoadAgent(t.TempDir(), repo, "probe")
	if err != nil {
		t.Fatal(err)
	}
	term := Terminal{Agent: &agent.Agent{Mode: "auto", Workspace: &workspace.Workspace{}}}
	var out strings.Builder
	term.frameTrace.Out = &out
	term.traceProfile(p)
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	want := []string{
		"event=profile_key_ignored name=probe key=permission_mode reason=project_cannot_set_permissions",
		`event=profile_key_ignored name=probe key=unknown\nkey reason=unknown_key`,
		"event=profile_resolved agent=main name=probe source=project mod= prompt=gx tools=read_file",
		"event=profile_mode agent=main name=probe parent=auto mode=auto",
	}
	if len(lines) != len(want) {
		t.Fatal(out.String())
	}
	for i, s := range want {
		if !strings.HasSuffix(lines[i], " [profile] "+s) {
			t.Errorf("got %q, want %q", lines[i], s)
		}
	}
}
