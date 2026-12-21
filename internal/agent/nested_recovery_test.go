package agent

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gx/internal/model"
	"gx/internal/profile"
	"gx/internal/session"
	"gx/internal/workspace"
)

func TestNestedCrashRecovery(t *testing.T) {
	const crashExit = 72
	const ready = "Helper interruption recovered."
	const childEnv = "GX_NESTED_CRASH_TEST"
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if scenario := os.Getenv(childEnv); scenario != "" {
		a := openRecoveryAgent(t, os.Getenv("GX_NESTED_CRASH_DIR"), false)
		provider := turnFunc(func(_ context.Context, messages []model.Message, _ []model.Tool, _ func(string)) (model.Message, error) {
			prompt := messages[len(messages)-1].Content
			if prompt == "Start helper." {
				os.Exit(crashExit)
			}
			target := ""
			switch prompt {
			case "Start main.":
				target = "lead"
			case "Start lead.":
				target = "helper"
			}
			if target == "" {
				return model.Message{Role: "assistant", Content: "Waiting."}, nil
			}
			return model.Message{Role: "assistant", Calls: []model.Call{{ID: target, Name: "subagent", Arguments: `{"request":{"action":"message","agent":"` + target + `","message":"Start ` + target + `."}}`}}}, nil
		})
		a.Provider = provider
		a.ChildProvider = func(Provider, profile.AgentProfile) (Provider, string) { return provider, "fixture" }
		if scenario == "delegated" {
			t.Fatal("delegation returned before crash", a.Run(ctx, "Start main."))
		}
		lead, err := a.Session.OpenChild("lead")
		if err != nil {
			t.Fatal(err)
		}
		helper, err := lead.OpenChild("helper")
		if err != nil {
			t.Fatal(err)
		}
		if err := errors.Join(helper.Close(), lead.Close()); err != nil {
			t.Fatal(err)
		}
		row := a.Session.AgentRoster()[0].Agents[0]
		t.Fatal("direct helper returned before crash", a.RunChildPrompt(ctx, row, "Start helper.", nil))
	}
	for _, scenario := range []string{"delegated", "direct"} {
		t.Run(scenario, func(t *testing.T) {
			dir := t.TempDir()
			cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestNestedCrashRecovery$")
			cmd.Env = append(os.Environ(), childEnv+"="+scenario, "GX_NESTED_CRASH_DIR="+dir)
			out, err := cmd.CombinedOutput()
			var exited *exec.ExitError
			if !errors.As(err, &exited) || exited.ExitCode() != crashExit {
				t.Fatalf("expected helper-provider crash, got %v: %s", err, out)
			}
			a := openRecoveryAgent(t, dir, true)
			leadReports, mainReports := 0, 0
			a.ChildProvider = func(Provider, profile.AgentProfile) (Provider, string) {
				return turnFunc(func(_ context.Context, messages []model.Message, _ []model.Tool, _ func(string)) (model.Message, error) {
					report := messages[len(messages)-1].Content
					if !strings.Contains(report, `"agent":"helper"`) || !strings.Contains(report, `"outcome":"interrupted"`) || strings.Contains(report, `"started_by":"user"`) != (scenario == "direct") {
						return model.Message{}, errors.New("unexpected recovery request: " + report)
					}
					leadReports++
					return model.Message{Role: "assistant", Content: ready}, nil
				}), "fixture"
			}
			a.Provider = turnFunc(func(_ context.Context, messages []model.Message, _ []model.Tool, _ func(string)) (model.Message, error) {
				if strings.Contains(messages[len(messages)-1].Content, ready) {
					mainReports++
				}
				return model.Message{Role: "assistant", Content: "Acknowledged."}, nil
			})
			if err := a.ResumeRequest(ctx); err != nil {
				t.Fatal(err)
			}
			if leadReports != 1 || mainReports != 1 {
				t.Fatalf("lead reports %d, main reports %d", leadReports, mainReports)
			}
			if err := a.Session.Close(); err != nil {
				t.Fatal(err)
			}
			again := openRecoveryAgent(t, dir, true)
			if err := again.Session.RestoreNestedTasks(); err != nil {
				t.Fatal(err)
			}
			if again.Session.HasPendingForegroundWork() || again.Session.HasPendingTurn() {
				t.Fatal("second resume found settled work")
			}
		})
	}
}

func openRecoveryAgent(t *testing.T, dir string, resume bool) *Agent {
	t.Helper()
	w, err := workspace.Open(dir, filepath.Join(dir, "unused-auth"))
	if err != nil {
		t.Fatal(err)
	}
	s, err := session.Open(filepath.Join(dir, "state"), dir, resume)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return &Agent{Session: s, Workspace: w, Mode: "full-access", Print: func(string) {}}
}
