package acp

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"gx/internal/agent"
	"gx/internal/profile"
	"gx/internal/session"
	"gx/internal/workspace"
)

func TestEditorTrustedCompactionHooks(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell fixture")
	}
	t.Setenv("AI_AGENT", "")
	root, storage := t.TempDir(), t.TempDir()
	w, err := workspace.Open(root, "")
	if err != nil {
		t.Fatal(err)
	}
	ss, err := session.Open(storage, root, false)
	if err != nil {
		t.Fatal(err)
	}
	defer ss.Close()
	p := compactEditorProvider{}
	var wire bytes.Buffer
	s := server{initialized: true, notices: true, out: json.NewEncoder(&wire), active: &active{a: &agent.Agent{HookSurface: "acp", Profile: storage, Session: ss, Workspace: w, Provider: &p, Mode: "auto"}}}
	for _, text := range []string{"first", "second"} {
		if _, issue := editorTestPrompt(t, &s, &wire, text); issue != nil {
			t.Fatal(issue)
		}
	}
	dir := filepath.Join(root, ".gx")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(storage, "settings.json"), []byte(`{"experimental":{"hooks":true}}`), 0600); err != nil {
		t.Fatal(err)
	}
	for _, block := range []bool{true, false} {
		var pre string
		if block {
			pre = "echo 'Blocked by policy' >&2; exit 2"
		} else {
			pre = "printf 'Keep test results' "
		}
		document := map[string]any{"hooks": map[string]any{"PreCompact": []any{map[string]any{"hooks": []any{map[string]any{"type": "command", "command": pre}}}}, "PostCompact": []any{map[string]any{"hooks": []any{map[string]any{"type": "command", "command": "cat > post.json"}}}}}}
		data, err := json.Marshal(document)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "hooks.json"), data, 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := profile.ChangeHookTrust(context.Background(), storage, root, true); err != nil {
			t.Fatal(err)
		}
		result, issue := editorTestPrompt(t, &s, &wire, "/compact")
		if block {
			if issue == nil || *issue != (rpcError{-32600, "Compaction blocked by hook."}) || !strings.Contains(wire.String(), `"sessionUpdate":"notice","severity":"warning","title":"A hook blocked this compaction: Blocked by policy"`) || p.requests != 2 {
				t.Fatal(result, issue, wire.String(), p.requests)
			}
			if _, err := os.Stat(filepath.Join(root, "post.json")); !os.IsNotExist(err) {
				t.Fatal(err)
			}
		} else {
			if issue != nil || result.StopReason != "end_turn" || p.requests != 3 {
				t.Fatal(result, issue, p.requests)
			}
			data, err := os.ReadFile(filepath.Join(root, "post.json"))
			if err != nil || !strings.Contains(string(data), `"fx_surface":"acp"`) {
				t.Fatal(string(data), err)
			}
		}
	}
	if _, issue := editorTestPrompt(t, &s, &wire, "continue"); issue != nil {
		t.Fatal(issue)
	}
	history, _ := json.Marshal(p.history)
	if !strings.Contains(string(history), "Retain the build decision.") || strings.Contains(string(history), "Keep test results") {
		t.Fatal(string(history))
	}
}
