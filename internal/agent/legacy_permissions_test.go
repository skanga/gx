package agent

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"gx/internal/model"
	"gx/internal/permissions"
	"gx/internal/session"
)

func TestResumedCommandRulesAtAdmission(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses touch")
	}
	a, store := newTestAgent(t, "ask")
	a.Session.Close()
	if err := os.CopyFS(store, os.DirFS("../../testdata/legacy-session")); err != nil {
		t.Fatal(err)
	}
	const id = "IerT7Kltrcr8"
	dir := filepath.Join(store, "sessions", id)
	fixture, err := os.ReadFile("../../testdata/legacy-command-rules/permissions.json")
	if err != nil {
		t.Fatal(err)
	}
	var rules struct {
		Version int              `json:"schema_version"`
		Next    int              `json:"next_generation"`
		Rules   []map[string]any `json:"rules"`
	}
	if err := json.Unmarshal(fixture, &rules); err != nil {
		t.Fatal(err)
	}
	field := func(s string) string { return string(binary.BigEndian.AppendUint64(nil, uint64(len(s)))) + s }
	osName := runtime.GOOS
	if osName == "darwin" {
		osName = "macos"
	}
	original := rules.Rules[0]
	suffix := field("/private/tmp/fx-v1-fixtures/workspace") + field("foreground") + field("macos")
	key := func(command string) string {
		return field("fx-permission-state-v2") + field(command) + field(a.Workspace.Root) + field("foreground") + field(osName)
	}
	if original["canonical"] != field("fx-permission-state-v2")+field("touch conv-allowed")+suffix {
		t.Fatal("unexpected fx fixture identity")
	}
	original["canonical"] = key("touch conv-allowed")
	rules.Next = 3
	rules.Rules = append(rules.Rules, map[string]any{"id": 2, "generation": 2, "kind": "command", "canonical": key("touch denied"), "decision": "deny", "display_identity": "shell.run touch denied"})
	data, err := json.Marshal(rules)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "permissions.json"), data, 0600); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		a.Session, err = session.OpenStoredID(store, a.Workspace.Root, id)
		if err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			a.Session.Close()
		}
	}
	for _, tc := range []struct {
		name, command, cwd, hook, retry string
		own, allow, prompt              bool
	}{
		{name: "changed cwd", command: "touch conv-allowed", cwd: t.TempDir(), own: true, prompt: true},
		{name: "hook asks", command: "touch conv-allowed", hook: "ask", own: true, prompt: true},
		{name: "retry asks", command: "touch conv-allowed", retry: "unknown outcome", own: true, prompt: true},
		{name: "parent grant stays local", command: "touch conv-allowed", prompt: true},
		{name: "deny survives hook allow", command: "touch denied", hook: "allow", own: true},
		{name: "deny survives hook ask", command: "touch denied", hook: "ask", own: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			args := map[string]string{"command": tc.command}
			if tc.cwd != "" {
				args["cwd"] = tc.cwd
			}
			ctx := context.Background()
			act, err := a.Workspace.Prepare(ctx, toolCall("probe", "shell", args))
			if err != nil {
				t.Fatal(err)
			}
			asked := false
			a.Confirm = func(context.Context, ApprovalPrompt) (string, error) { asked = true; return "no", nil }
			allow, _, err := a.authorize(ctx, "ask", "", tc.hook, tc.retry, act, new(permissions.Turn), tc.own)
			if err != nil || allow != tc.allow || asked != tc.prompt {
				t.Fatalf("allow %v, asked %v, err %v", allow, asked, err)
			}
		})
	}

	var calls []model.Call
	for _, s := range []string{"conv-allowed", "denied", "different"} {
		calls = append(calls, toolCall(s, "shell", map[string]string{"command": "touch " + s}))
	}
	prompts := 0
	a.Confirm = func(context.Context, ApprovalPrompt) (string, error) { prompts++; return "no", nil }
	a.Provider = scripted(t, calls, nil)
	if err := a.Run(context.Background(), "test saved permissions"); err != nil {
		t.Fatal(err)
	}
	if prompts != 1 {
		t.Fatalf("got %d prompts, want only changed command to prompt", prompts)
	}
	if _, err := os.Stat(filepath.Join(a.Workspace.Root, "conv-allowed")); err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{"denied", "different"} {
		if _, err := os.Stat(filepath.Join(a.Workspace.Root, s)); !os.IsNotExist(err) {
			t.Fatalf("unexpected %s result: %v", s, err)
		}
	}
}
