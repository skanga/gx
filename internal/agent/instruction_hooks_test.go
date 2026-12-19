package agent

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"gx/internal/model"
	"gx/internal/profile"
)

func TestInstructionsLoadedBySourceAndStamp(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell fixture")
	}
	a, root := newTestAgent(t, "full-access")
	a.Profile, a.HookSurface = root, "ask"
	t.Setenv("AI_AGENT", "")
	write := func(path, body string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(root, "settings.json"), `{"experimental":{"hooks":true}}`)
	write(filepath.Join(root, "hooks.json"), `{"hooks":{"InstructionsLoaded":[{"matcher":"session_start","hooks":[{"id":"root","type":"command","command":"cat >> loaded; echo >> loaded; exit 2"}]},{"matcher":"nested_traversal","hooks":[{"id":"nested","type":"command","command":"cat >> loaded; echo >> loaded"}]}]}}`)
	if _, err := profile.ChangeHookTrust(context.Background(), root, a.Workspace.Root, true); err != nil {
		t.Fatal(err)
	}
	base := a.Workspace.Root
	if err := os.MkdirAll(filepath.Join(base, "sub", "deeper"), 0700); err != nil {
		t.Fatal(err)
	}
	write(filepath.Join(base, "AGENTS.md"), "ROOT SECRET")
	write(filepath.Join(base, "sub", "AGENTS.md"), "NESTED RULE")
	write(filepath.Join(base, "sub", "deeper", "file"), "contents")
	calls := 0
	a.Provider = turnFunc(func(_ context.Context, h []model.Message, _ []model.Tool, _ func(string)) (model.Message, error) {
		calls++
		for _, m := range h {
			if strings.Contains(m.Content, "ROOT SECRET") {
				t.Fatal(m)
			}
		}
		if !strings.Contains(h[0].Content, `<project-rules-omitted from="AGENTS.md" reason="a hook left it out" />`) {
			t.Fatal(h[0])
		}
		if calls == 1 || calls == 3 {
			return model.Message{Role: "assistant", Calls: []model.Call{toolCall("read", "read_file", map[string]string{"path": "sub/deeper/file"})}}, nil
		}
		if !strings.Contains(h[len(h)-1].Content, "NESTED RULE") {
			t.Fatal(h)
		}
		return model.Message{Role: "assistant", Content: "ok"}, nil
	})
	if err := a.Run(context.Background(), "read the file"); err != nil {
		t.Fatal(err)
	}
	write(filepath.Join(base, "sub", "AGENTS.md"), "NESTED RULE CHANGED")
	if err := a.Run(context.Background(), "read again"); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(base, "loaded"))
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	if len(lines) != 3 {
		t.Fatal(lines)
	}
	for i, l := range lines {
		var event struct {
			Reason string `json:"load_reason"`
			File   string `json:"file_path"`
			Event  string `json:"hook_event_name"`
		}
		reason, file := "nested_traversal", filepath.Join(base, "sub", "AGENTS.md")
		if i == 0 {
			reason, file = "session_start", filepath.Join(base, "AGENTS.md")
		}
		if json.Unmarshal([]byte(l), &event) != nil || event.Event != "InstructionsLoaded" || event.File != file || event.Reason != reason {
			t.Fatal(l)
		}
	}
}
