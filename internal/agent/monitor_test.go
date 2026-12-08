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
