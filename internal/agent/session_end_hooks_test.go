package agent

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"gx/internal/profile"
	"gx/internal/session"
)

func endHookFixture(t *testing.T, command string) (*Agent, string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell fixture")
	}
	a, root := newTestAgent(t, "auto")
	t.Setenv("AI_AGENT", "")
	a.Profile, a.HookSurface = root, "ask"
	doc, err := json.Marshal(map[string]any{"hooks": map[string]any{"SessionEnd": []any{map[string]any{"hooks": []any{map[string]string{"type": "command", "command": command}}}}}})
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(root, "hooks.json"), doc, 0600); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(root, "settings.json"), []byte(`{"experimental":{"hooks":true}}`), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err = profile.ChangeHookTrust(context.Background(), root, a.Workspace.Root, true); err != nil {
		t.Fatal(err)
	}
	return a, filepath.Join(a.Workspace.Root, "ends")
}

func TestSessionEndOnlyOnceForStartedParent(t *testing.T) {
	a, path := endHookFixture(t, "cat >> ends; echo >> ends")
	id := a.Session.ID()
	var end SessionEndHooks
	defer end.Close()
	end.End(a, "exit")
	a.sessionStart(context.Background())
	mode := a.PermissionMode()
	a.Mode = "ask"
	end.End(a, "exit")
	end.End(a, "exit")
	a.HookSurface = "subagent"
	a.sessionStart(context.Background())
	end.End(a, "exit")
	a.Session.Close()
	a.Session = session.NewEphemeral(a.Workspace.Root)
	a.HookSurface = "ask"
	a.sessionStart(context.Background())
	end.End(a, "exit")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var in map[string]any
	if err = json.Unmarshal(data, &in); err != nil {
		t.Fatal(err, string(data))
	}
	for k, v := range map[string]any{"hook_event_name": "SessionEnd", "reason": "exit", "fx_surface": "ask", "session_id": id, "permission_mode": mode, "transcript_path": nil} {
		if got, ok := in[k]; !ok || got != v {
			t.Fatalf("%s = %v; expected %v", k, got, v)
		}
	}
}

func TestSessionEndSwitchAndExitBudget(t *testing.T) {
	a, path := endHookFixture(t, "cat >> ends; echo >> ends; sleep 30; echo late >> ends")
	var end SessionEndHooks
	defer end.Close()
	a.sessionStart(context.Background())
	start := time.Now()
	end.End(a, "other")
	if time.Since(start) > time.Second {
		t.Fatal("switch waited for a slow hook")
	}
	deadline := time.Now().Add(3 * time.Second)
	for {
		b, _ := os.ReadFile(path)
		if strings.Contains(string(b), `"reason":"other"`) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("switch hook did not start")
		}
		time.Sleep(10 * time.Millisecond)
	}
	a.sessionStart(context.Background())
	start = time.Now()
	end.End(a, "exit")
	end.Close()
	if elapsed := time.Since(start); elapsed < time.Second || elapsed > 4*time.Second {
		t.Fatal("unexpected exit wait", elapsed)
	}
	b, err := os.ReadFile(path)
	if err != nil || !strings.Contains(string(b), `"reason":"exit"`) || strings.Contains(string(b), "late") {
		t.Fatal(string(b), err)
	}
}
