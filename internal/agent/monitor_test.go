package agent

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gx/internal/model"
	"gx/internal/workspace"
)

func TestMonitorStartShellApproval(t *testing.T) {
	for _, tc := range []struct {
		name, mode    string
		toolbox, deny bool
	}{
		{"direct user refusal", "ask", false, false},
		{"toolbox bash deny", "auto", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, storage := newTestAgent(t, tc.mode)
			a.Profile = storage
			a.Workspace.Monitors = workspace.NewMonitors(storage, "test")
			defer a.Workspace.TerminateShellJobs()
			const command = "echo started > marker"
			call := toolCall("watch", "monitor", map[string]string{"action": "start", "command": command})
			if tc.toolbox {
				a.Workspace.Placement = workspace.ToolPlacement{"monitor": true}
				call = model.Call{ID: call.ID, Name: "toolbox", Arguments: `{"run":"monitor","arguments":` + call.Arguments + "}"}
			}
			prompts := 0
			if tc.deny {
				if err := os.WriteFile(filepath.Join(storage, "settings.json"), []byte(`{"permission":{"bash":"deny"}}`), 0600); err != nil {
					t.Fatal(err)
				}
			} else {
				a.Confirm = func(_ context.Context, p ApprovalPrompt) (string, error) {
					prompts++
					if !strings.Contains(p.Text, command) {
						t.Errorf("command missing from prompt %q", p.Text)
					}
					return "no", nil
				}
			}
			a.Provider = scripted(t, []model.Call{call}, nil)
			if err := a.Run(context.Background(), "Watch the job."); err != nil {
				t.Fatal(err)
			}
			ops := a.Session.Operations()
			if len(ops) != 1 || ops[0].Status != "denied" || (!tc.deny && prompts != 1) {
				t.Fatalf("prompts %d, operations %#v", prompts, ops)
			}
			if _, err := os.Stat(filepath.Join(a.Workspace.Root, "marker")); !os.IsNotExist(err) || a.Workspace.Monitors.Count() != 0 {
				t.Fatalf("refused monitor ran, stat error %v", err)
			}
		})
	}
}

func TestMonitorToolboxVisibility(t *testing.T) {
	for _, tc := range []struct {
		name, permission, mode string
		enabled, listed, shell bool
	}{
		{"off", "{}", "auto", false, false, true},
		{"shell denied", `{"shell":"deny"}`, "auto", true, false, false},
		{"monitor denied", `{"monitor":"deny"}`, "auto", true, false, true},
		{"on", "{}", "auto", true, true, true},
		{"full access", `{"shell":"deny"}`, "full-access", true, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, storage := newTestAgent(t, tc.mode)
			a.Profile = storage
			if tc.enabled {
				a.Workspace.Monitors = workspace.NewMonitors(storage, "test")
			}
			a.Workspace.Placement = workspace.ToolPlacement{"monitor": true}
			if err := os.WriteFile(filepath.Join(storage, "settings.json"), []byte(`{"permission":`+tc.permission+"}"), 0600); err != nil {
				t.Fatal(err)
			}
			calls := []model.Call{
				{ID: "open", Name: "toolbox", Arguments: `{"open":"monitor","kind":"tool"}`},
				{ID: "run", Name: "toolbox", Arguments: `{"run":"monitor","arguments":{"action":"list"}}`},
			}
			a.Provider = turnFunc(func(_ context.Context, history []model.Message, tools []model.Tool, _ func(string)) (model.Message, error) {
				shell := false
				for _, tool := range tools {
					if tool.Name == "monitor" {
						t.Fatal("monitor offered directly")
					}
					if tool.Name == "shell" {
						shell = true
					}
				}
				if shell != tc.shell || strings.Contains(history[0].Content, "- monitor:") != tc.listed {
					t.Fatal("unexpected shell or monitor visibility")
				}
				if len(calls) == 0 {
					return model.Message{Role: "assistant", Content: "done"}, nil
				}
				call := calls[0]
				calls = calls[1:]
				return model.Message{Role: "assistant", Calls: []model.Call{call}}, nil
			})
			if err := a.Run(context.Background(), "List monitors."); err != nil {
				t.Fatal(err)
			}
			ops := a.Session.Operations()
			if len(ops) != 2 || strings.Contains(ops[0].Result, `"name":"monitor"`) != tc.listed || strings.Contains(ops[1].Result, "No monitors") != tc.listed {
				t.Fatal(ops)
			}
		})
	}
}
