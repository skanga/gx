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
	"gx/internal/provider"
	"gx/internal/session"
	"gx/internal/testutil"
	"gx/internal/workspace"
)

func TestEditorConfigHookBeforeMutation(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX hook command")
	}
	t.Setenv("AI_AGENT", "")
	ctx := context.Background()
	root, storage := testutil.Workspace(t), t.TempDir()
	w, err := workspace.Open(root, "")
	if err != nil {
		t.Fatal(err)
	}
	ss, err := session.Open(storage, root, false)
	if err != nil {
		t.Fatal(err)
	}
	defer ss.Close()
	const doc = `{"hooks":{"ConfigChange":[{"hooks":[{"type":"command","id":"guard","command":"cat >> events; echo >> events; if test -f deny; then echo '{\"decision\":\"block\",\"reason\":\"locked\",\"systemMessage\":\"checked\"}'; fi"}]}]}}`
	for name, body := range map[string]string{"settings.json": `{"experimental":{"hooks":true}}`, "hooks.json": doc} {
		if err := os.WriteFile(filepath.Join(storage, name), []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := profile.ChangeHookTrust(ctx, storage, root, true); err != nil {
		t.Fatal(err)
	}
	c := &provider.Client{Model: "openai/fixture", Protocol: "gateway"}
	v := &active{a: &agent.Agent{HookSurface: "acp", Workspace: w, Profile: storage, Session: ss, Mode: "auto", Provider: c}, catalog: []provider.CatalogModel{{ID: c.Model, Capabilities: &provider.Capabilities{Fast: true, Ultrafast: true, Efforts: []string{"high"}}}}}
	var wire bytes.Buffer
	s := server{active: v, initialized: true, out: json.NewEncoder(&wire)}
	run := func(key, value string) *rpcError {
		args, _ := json.Marshal(object{"sessionId": ss.ID(), "configId": key, "value": value})
		_, issue := s.dispatch(ctx, packet{Method: "session/set_config_option", Params: args})
		return issue
	}
	if err := os.WriteFile(filepath.Join(root, "deny"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	settings := []struct{ key, value, source, field, prior, next string }{
		{"mode", "ask", "permissions", "permission_mode", "auto", "ask"},
		{"effort", "high", "effort", "effort", "auto", "high"},
		{"fast", "true", "settings", "fast_mode", "off", "on"},
		{"ultrafast", "true", "settings", "ultrafast_mode", "off", "on"},
	}
	for i, tc := range settings {
		s.notices = i != 0
		wire.Reset()
		issue := run(tc.key, tc.value)
		if issue == nil || *issue != (rpcError{-32602, "A hook refused this setting change: locked"}) {
			t.Fatal(tc, issue)
		}
		if s.notices != strings.Contains(wire.String(), `"title":"Hook guard: checked"`) || !s.notices && wire.Len() != 0 {
			t.Fatal(wire.String())
		}
	}
	if v.a.PermissionMode() != "auto" || ss.ReasoningEffort() == "high" || ss.FastMode(nil, false) || ss.UltrafastMode(nil) {
		t.Fatal("refused setting was applied")
	}
	if mode, err := profile.PermissionMode(storage); err != nil || mode != "auto" {
		t.Fatal(mode, err)
	}
	if err := os.Remove(filepath.Join(root, "deny")); err != nil {
		t.Fatal(err)
	}
	for _, tc := range settings {
		for i := 0; i < 2; i++ {
			if issue := run(tc.key, tc.value); issue != nil {
				t.Fatal(tc, issue)
			}
		}
	}
	if mode, err := profile.PermissionMode(storage); err != nil || mode != "ask" || s.permissionMode != "ask" || ss.ReasoningEffort() != "high" || !ss.UltrafastMode(nil) {
		t.Fatal(mode, err)
	}
	raw, err := os.ReadFile(filepath.Join(root, "events"))
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	if len(lines) != 2*len(settings) {
		t.Fatal(lines)
	}
	for i, line := range lines {
		tc := settings[i%len(settings)]
		var msg map[string]any
		if err := json.Unmarshal([]byte(line), &msg); err != nil {
			t.Fatal(err)
		}
		for key, want := range map[string]any{"hook_event_name": "ConfigChange", "fx_surface": "acp", "session_id": ss.ID(), "cwd": root, "permission_mode": "", "transcript_path": nil, "source": tc.source, "key": tc.field, "old_value": tc.prior, "new_value": tc.next} {
			if got, ok := msg[key]; !ok || got != want {
				t.Fatalf("%s: got %v want %v", key, got, want)
			}
		}
	}
	// Reject an unsupported change before invoking the settings hook.
	v.catalog[0].Capabilities.Fast = false
	if issue := run("fast", "true"); issue == nil || issue.Code != -32602 || !strings.Contains(issue.Message, c.Model) {
		t.Fatal(issue)
	}
	v.catalog[0].Capabilities.Fast = true
	if after, err := os.ReadFile(filepath.Join(root, "events")); err != nil || !bytes.Equal(after, raw) {
		t.Fatal("unsupported speed triggered a hook", err)
	}
	// Selecting a model has its own before/after events. A repeated selection
	// and a refused switch have no after event.
	modelHooks := `{"hooks":{"PreModelSwitch":[{"hooks":[{"id":"pre","type":"command","command":"cat >> switches; echo >> switches; if test -f deny; then echo pinned >&2; exit 2; fi"}]}],"PostModelSwitch":[{"hooks":[{"id":"post","type":"command","command":"cat >> switches; echo >> switches; echo '{\"systemMessage\":\"applied\"}'"}]}]}}`
	if err := os.WriteFile(filepath.Join(storage, "hooks.json"), []byte(modelHooks), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := profile.ChangeHookTrust(ctx, storage, root, true); err != nil {
		t.Fatal(err)
	}
	c.Protocol = "chat"
	s.opts.NewProvider = func(string) *provider.Client { return c }
	if err := os.WriteFile(filepath.Join(root, "deny"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	if issue := run("model", "other"); issue == nil || issue.Message != "A hook refused the model change: pinned" || c.Model != "openai/fixture" {
		t.Fatal(issue, c.Model)
	}
	if err := os.Remove(filepath.Join(root, "deny")); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if issue := run("model", "other"); issue != nil {
			t.Fatal(issue)
		}
	}
	if c.Model != "other" || strings.Count(wire.String(), "Hook post: applied") != 1 {
		t.Fatal(c.Model, wire.String())
	}
	raw, err = os.ReadFile(filepath.Join(root, "switches"))
	if err != nil {
		t.Fatal(err)
	}
	lines = strings.Split(strings.TrimSpace(string(raw)), "\n")
	if len(lines) != 3 {
		t.Fatal(lines)
	}
	for i, name := range []string{"PreModelSwitch", "PreModelSwitch", "PostModelSwitch"} {
		var fields map[string]any
		if err := json.Unmarshal([]byte(lines[i]), &fields); err != nil {
			t.Fatal(err)
		}
		if fields["hook_event_name"] != name || fields["old_model"] != "openai/fixture" || fields["new_model"] != "other" || fields["fx_surface"] != "acp" {
			t.Fatal(fields)
		}
	}

}
