package agent

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"gx/internal/mcp"
	"gx/internal/model"
	"gx/internal/profile"
	"gx/internal/workspace"
)

func TestEditorToolsOfferedToProvider(t *testing.T) {
	a, storage := newTestAgent(t, "auto")
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip(err)
	}
	script, err := filepath.Abs("../../tests/integration/mcp_stdio.py")
	if err != nil {
		t.Fatal(err)
	}
	wire := filepath.Join(storage, "fixture-wire")
	config := func(name string, prefs map[string]any) map[string]any {
		return map[string]any{"name": name, "command": python, "args": []string{script}, "env": []map[string]string{{"name": "WIRE", "value": wire + name}, {"name": "EXPECTED_DIR", "value": a.Workspace.Root}, {"name": "MODE", "value": "typed"}}, "_meta": map[string]any{"fx": prefs}}
	}
	raw, err := json.Marshal([]any{config("fixture", map[string]any{"shared": false}), config("lazy", map[string]any{"shared": false, "alwaysLoaded": false})})
	if err != nil {
		t.Fatal(err)
	}
	servers, err := mcp.ParseEditorServers(raw)
	if err != nil {
		t.Fatal(err)
	}
	a.Profile = storage
	a.MCP = &mcp.Runtime{EditorServers: servers}
	defer a.MCP.Close()
	if err := os.WriteFile(filepath.Join(storage, profile.SettingsFile), []byte(`{"permission":{"mcp_fixture_*":"allow","mcp_fixture_echo":"deny"}}`), 0600); err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{"auto", "full-access", "ask"} {
		if err := a.SetPermissionMode(mode); err != nil {
			t.Fatal(err)
		}
		requests := 0
		a.Provider = turnFunc(func(_ context.Context, history []model.Message, tools []model.Tool, _ func(string)) (model.Message, error) {
			requests++
			var names []string
			for _, tool := range tools {
				if strings.HasPrefix(tool.Name, "mcp_") {
					names = append(names, tool.Name)
					if tool.Parameters["properties"] == nil || !strings.Contains(tool.Description, "Server instructions: Handbook") {
						t.Fatalf("incomplete editor tool %#v", tool)
					}
				}
			}
			want := []string{"mcp_fixture_second"}
			if mode == "full-access" {
				want = []string{"mcp_fixture_echo", "mcp_fixture_second"}
			}
			if !slices.Equal(names, want) {
				t.Errorf("%s: got %v, want %v", mode, names, want)
			}
			if mode == "full-access" {
				if requests == 1 {
					return model.Message{Role: "assistant", Calls: []model.Call{{ID: "direct", Name: "mcp_fixture_echo", Arguments: `{"text":"40","count":9007199254740993,"ratio":2.5,"active":false,"items":["x",2],"filter":{"key":"01"},"either":"40"}`}}}, nil
				}
				if !strings.Contains(history[len(history)-1].Content, "STDIO_ECHO_OK") {
					t.Fatalf("missing direct tool output: %v", history[len(history)-1])
				}
			}
			return model.Message{Role: "assistant", Content: "done"}, nil
		})
		if err := a.Run(context.Background(), "say hello"); err != nil || requests == 0 {
			t.Fatalf("provider requests %d, err %v", requests, err)
		}
	}
	if err := a.SetPermissionMode("full-access"); err != nil {
		t.Fatal(err)
	}
	a.MCP.WorkspaceOnly = true
	if err := os.WriteFile(filepath.Join(storage, "mcp.json"), []byte(`{"mcpServers":{"profile-only":{"command":"gx-test-unused"}}}`), 0600); err != nil {
		t.Fatal(err)
	}
	a.Provider = scripted(t, []model.Call{{ID: "delegate", Name: "subagent", Arguments: `{"request":{"action":"message","agent":"helper","message":"Call the editor tool"}}`}}, nil)
	childCalled := false
	a.ChildProvider = func(Provider, profile.AgentProfile) (Provider, string) {
		return turnFunc(func(_ context.Context, history []model.Message, tools []model.Tool, _ func(string)) (model.Message, error) {
			for _, msg := range history {
				if strings.Contains(msg.Content, "profile-only") {
					t.Error("profile MCP server leaked into editor child context")
				}
			}
			if !slices.ContainsFunc(tools, func(tool model.Tool) bool { return tool.Name == "mcp_fixture_echo" }) {
				t.Error("editor tool missing from child request")
			}
			last := history[len(history)-1]
			if last.Role == "tool" {
				childCalled = strings.Contains(last.Content, "STDIO_ECHO_OK")
				return model.Message{Role: "assistant", Content: "Tool checked."}, nil
			}
			return model.Message{Role: "assistant", Calls: []model.Call{{ID: "child-echo", Name: "mcp_fixture_echo", Arguments: `{"text":"40","count":9007199254740993,"ratio":2.5,"active":false,"items":["x",2],"filter":{"key":"01"},"either":"40"}`}}}, nil
		}), "fixture"
	}
	if err := a.Run(context.Background(), "delegate the check"); err != nil || !childCalled {
		t.Fatalf("child tool succeeded=%t, run error=%v", childCalled, err)
	}
	if _, err := os.Stat(wire + "lazy"); !os.IsNotExist(err) {
		t.Fatalf("lazy server started: %v", err)
	}
}

// fx refuses a waiting child's call when main cannot resolve its name.
func TestParentChecksDelegatedToolNames(t *testing.T) {
	for _, surface := range []string{"terminal", "acp"} {
		t.Run(surface, func(t *testing.T) {
			a, storage := newTestAgent(t, "ask")
			a.HookSurface, a.Profile = surface, storage
			a.children = &askChildren{advertisedTools: []model.Tool{{Name: "mcp_allowed"}, {Name: "mcp_denied"}}}
			if err := os.WriteFile(filepath.Join(storage, profile.SettingsFile), []byte(`{"permission":{"mcp_allowed":"allow","mcp_denied":"deny"}}`), 0600); err != nil {
				t.Fatal(err)
			}
			for _, tc := range []struct {
				name, reason string
				allow        bool
			}{
				{"unknown_builtin", "cannot check", false},
				{"mcp_only_in_child", "cannot check", false},
				{"mcp_allowed", "Configured MCP allow rule", true},
				{"mcp_denied", "policy_denied", false},
			} {
				ctx := context.Background()
				reply := a.checkChildApproval(ctx, &childApproval{ctx: ctx, agent: "helper", action: &workspace.Action{Call: model.Call{Name: tc.name, Arguments: "{}"}}})
				if reply.allow != tc.allow || !strings.Contains(reply.reason, tc.reason) {
					t.Errorf("%s: %+v", tc.name, reply)
				}
			}
		})
	}
}
