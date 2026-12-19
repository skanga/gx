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
	"gx/internal/testutil"
	"gx/internal/workspace"
)

func TestResumedCommandRulesAtAdmission(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses touch")
	}
	a, store := newTestAgent(t, "ask")
	a.Session.Close()
	id := testutil.CopyLegacySession(t, store, a.Workspace.Root)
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

func TestImportedStructuredRulesAtAdmission(t *testing.T) {
	a, store := newTestAgent(t, "ask")
	root := a.Workspace.Root
	a.Session.Close()
	id := testutil.CopyLegacySession(t, store, a.Workspace.Root)
	const readArgs = `{"path": "sample"}`
	const globArgs = `{"pattern":"*.go"}`
	const grepArgs = `{"pattern":"demo","mode":"count"}`
	target := filepath.Join(root, "sample")
	if err := os.WriteFile(target, []byte("demo"), 0600); err != nil {
		t.Fatal(err)
	}
	// Encode fx fields independently of the runtime key builder.
	rule := func(id uint64, tool, args, decision string, targets ...string) map[string]any {
		var key []byte
		for _, s := range append([]string{"fx-permission-state-v1", tool, args}, targets...) {
			key = binary.BigEndian.AppendUint64(key, uint64(len(s)))
			key = append(key, s...)
		}
		return map[string]any{"id": id, "generation": id, "kind": "structured_tool", "canonical": string(key), "decision": decision, "display_identity": tool}
	}
	rules := []map[string]any{rule(1, "read_file", readArgs, "allow", "target", target), rule(2, "glob_files", globArgs, "deny", "target", root), rule(3, "grep_files", grepArgs, "allow", "target", root)}
	const pathArgs = `{"paths":["sample","second"],"focus":"compare"}`
	const idArgs = `{"image_ids":[1],"focus":"inspect"}`
	second := filepath.Join(root, "second")
	if err := os.WriteFile(second, []byte("second"), 0600); err != nil {
		t.Fatal(err)
	}
	rules = append(rules, rule(4, "vision", pathArgs, "allow", "image", target, "image", second),
		rule(5, "vision", idArgs, "deny", "target", "vision"))
	const fetchArgs = `{"url":"https://example.com/docs"}`
	const installArgs = `{"source":"example/pack","skill":"lint"}`
	rules = append(rules,
		rule(6, "web_fetch", fetchArgs, "allow", "target", "domain:example.com"),
		rule(7, "install_skill", installArgs, "allow", "target", "example/pack#lint"),
		rule(8, "web_fetch", `{"url":"https://example.com/private"}`, "deny", "target", "domain:example.com"))
	const monitorList = `{"action":"list"}`
	const monitorStop = `{"action":"stop","id":"shell-99"}`
	rules = append(rules, rule(9, "monitor", monitorList, "allow", "target", "monitor"),
		rule(10, "monitor", monitorStop, "deny", "target", "monitor"), rule(11, "mcp_fixture_echo", "{}", "deny", "target", "mcp_fixture_echo"))
	a.Workspace.Monitors = workspace.NewMonitors(store, id)
	a.Workspace.AttachmentCatalog = func() []model.Image { return []model.Image{{ID: 1}} }
	a.Workspace.InspectImages = func(context.Context, string, []model.Image, int) (model.VisionResult, error) {
		t.Fatal("preparing permission read image contents")
		return model.VisionResult{}, nil
	}
	file := filepath.Join(store, "sessions", id, "permissions.json")
	save := func(rows []map[string]any) {
		raw, err := json.Marshal(map[string]any{"schema_version": 2, "next_generation": len(rows) + 1, "rules": rows})
		if err != nil {
			t.Fatal(err)
		}
		if err = os.WriteFile(file, raw, 0600); err != nil {
			t.Fatal(err)
		}
	}
	save(append(rules, rule(12, "unported", readArgs, "deny", "target", target)))
	if s, err := session.OpenStoredID(store, root, id); err == nil {
		s.Close()
		t.Fatal("silently imported unsupported deny")
	}
	save(rules)
	s, err := session.OpenStoredID(store, root, id)
	if err != nil {
		t.Fatal(err)
	}
	s.Close()
	a.Session, err = session.OpenStoredID(store, root, id)
	if err != nil {
		t.Fatal(err)
	}
	check := func(tool, args string, wantAllow, wantPrompt bool) {
		t.Helper()
		ctx := context.Background()
		act, err := a.Workspace.Prepare(ctx, model.Call{Name: tool, Arguments: args})
		if err != nil {
			t.Fatal(err)
		}
		asked := false
		a.Confirm = func(context.Context, ApprovalPrompt) (string, error) { asked = true; return "no", nil }
		allow, _, err := a.authorize(ctx, "ask", "", "", "", act, new(permissions.Turn), true)
		if err != nil || allow != wantAllow || asked != wantPrompt {
			t.Fatalf("%s %s allow %v asked %v err %v", tool, args, allow, asked, err)
		}
	}
	if s.RuleDecision(permissions.FXDynamicKey("mcp_fixture_echo", "{}")) != "deny" || s.RuleDecision(permissions.FXDynamicKey("mcp_fixture_echo", "{ }")) != "" {
		t.Fatal("MCP denial lost its exact arguments")
	}
	check("monitor", monitorList, true, false)
	check("monitor", monitorStop, false, false)
	check("monitor", `{"action":"stop","id":"shell-98"}`, false, true)
	check("web_fetch", fetchArgs, true, false)
	check("web_fetch", `{"url":"https://example.com/private"}`, false, false)
	check("web_fetch", `{"url":"https://example.com/other"}`, false, true)
	check("web_fetch", `{"url": "https://example.com/docs"}`, false, true)
	check("install_skill", installArgs, true, false)
	check("install_skill", `{"source":"example/pack","skill":"other"}`, false, true)
	check("vision", pathArgs, true, false)
	check("vision", idArgs, false, false)
	check("vision", `{"paths":["second","sample"],"focus":"compare"}`, false, true)
	check("vision", `{"image_ids":[1],"focus":"other"}`, false, true)
	check("read_file", readArgs, true, false)
	check("read_file", `{"path":"sample"}`, false, true)
	check("glob_files", globArgs, false, false)
	check("grep_files", grepArgs, true, false)
	check("grep_files", `{"pattern":"changed","mode":"count"}`, false, true)
	t.Run("configured ask accepts only the saved identity", func(t *testing.T) {
		a.Profile = store
		settings := []byte(`{"permission":{"read":"ask","skill":"ask"}}`)
		if err := os.WriteFile(filepath.Join(store, "settings.json"), settings, 0600); err != nil {
			t.Fatal(err)
		}
		check("read_file", readArgs, true, false)
		check("read_file", `{"path":"sample"}`, false, true)
		check("install_skill", installArgs, true, false)
		check("install_skill", `{"source":"example/pack","skill":"other"}`, false, true)
	})
	t.Run("terminal rule for monitor controls", func(t *testing.T) {
		a.Profile = store
		settings := []byte(`{"permission":{"terminal":{"monitor":"allow"}}}`)
		if err := os.WriteFile(filepath.Join(store, "settings.json"), settings, 0600); err != nil {
			t.Fatal(err)
		}
		check("monitor", monitorStop, false, false)
		check("monitor", `{"action":"stop","id":"shell-98"}`, true, false)
	})
	t.Run("configured fetch deny overrides imported allow", func(t *testing.T) {
		a.Profile = store
		settings := []byte(`{"permission":{"web_fetch":{"domain:example.com":"deny"}}}`)
		if err := os.WriteFile(filepath.Join(store, "settings.json"), settings, 0600); err != nil {
			t.Fatal(err)
		}
		check("web_fetch", fetchArgs, false, false)
	})
	t.Run("retargeted symlink", func(t *testing.T) {
		other := filepath.Join(root, "new")
		if err := os.Rename(target, other); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(other, target); err != nil {
			t.Skipf("symlink unavailable: %v", err)
		}
		check("read_file", readArgs, false, true)
	})
}

func TestSavedMutationDecisionUsesPreparedFile(t *testing.T) {
	a, store := newTestAgent(t, "ask")
	root := a.Workspace.Root
	path := filepath.Join(root, "file")
	if err := os.WriteFile(path, []byte("old"), 0600); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	prepare := func(tool, args string) *workspace.Action {
		t.Helper()
		act, err := a.Workspace.Prepare(ctx, model.Call{Name: tool, Arguments: args})
		if err != nil {
			t.Fatal(err)
		}
		return act
	}
	const edit = `{"path":"file","old_string":"old","new_string":"new"}`
	const write = `{"path":"deep/new/file","content":"created"}`
	remember := func(tool, args, decision string) {
		t.Helper()
		act := prepare(tool, args)
		key, ok := permissions.ExactActionKey(act)
		if !ok || !key.Supported() {
			t.Fatal("missing mutation identity")
		}
		c, err := a.Session.PrepareRule(key, act.MutationPermissionLabel(), decision)
		if err != nil {
			t.Fatal(err)
		}
		if err = c.Apply(); err != nil {
			t.Fatal(err)
		}
	}
	remember("edit_file", edit, "allow")
	remember("write_file", write, "deny")
	if _, _, err := a.Session.Rename("saved mutations"); err != nil {
		t.Fatal(err)
	}
	id := a.Session.ID()
	a.Session.Close()
	var err error
	a.Session, err = session.OpenStoredID(store, root, id)
	if err != nil {
		t.Fatal(err)
	}
	check := func(tool, args, mode string, wantAllow, wantAsk bool) *workspace.Action {
		t.Helper()
		act := prepare(tool, args)
		asked := false
		a.Confirm = func(context.Context, ApprovalPrompt) (string, error) { asked = true; return "no", nil }
		allowed, _, err := a.authorize(ctx, mode, "", "", "", act, new(permissions.Turn), true)
		if err != nil || allowed != wantAllow || asked != wantAsk {
			t.Fatalf("%s %s allowed %v asked %v err %v", tool, args, allowed, asked, err)
		}
		return act
	}
	check("write_file", write, "ask", false, false)
	check("write_file", write, "full-access", false, false)
	if err := os.Mkdir(filepath.Join(root, "deep"), 0700); err != nil {
		t.Fatal(err)
	}
	check("write_file", write, "ask", false, true)
	check("edit_file", edit+" ", "ask", false, true)
	if err := os.WriteFile(path, []byte("old and extra"), 0600); err != nil {
		t.Fatal(err)
	}
	check("edit_file", edit, "ask", false, true)
	if err := os.WriteFile(path, []byte("old"), 0600); err != nil {
		t.Fatal(err)
	}
	original := check("edit_file", edit, "ask", true, false)
	if err := os.Rename(path, path+".prior"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("old"), 0600); err != nil {
		t.Fatal(err)
	}
	check("edit_file", edit, "ask", false, true)
	if _, err := original.Execute(ctx); err == nil {
		t.Fatal("stale action ran")
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(path+".prior", path); err != nil {
		t.Fatal(err)
	}
	if _, err := check("edit_file", edit, "ask", true, false).Execute(ctx); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(path); err != nil || string(got) != "new" {
		t.Fatal(string(got), err)
	}
}
