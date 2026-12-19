package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"gx/internal/model"
	"gx/internal/profile"
	"gx/internal/session"
)

func TestStopHookContinuation(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell fixture")
	}
	for _, tc := range []struct {
		name, event     string
		limit           uint64
		hooks, requests int
		suspend         bool
	}{
		{"once", "Stop", 0, 2, 2, false},
		{"always", "Stop", 0, 3, 4, false},
		{"step-budget", "Stop", 2, 1, 2, false},
		{"last-step", "Stop", 1, 0, 1, false},
		{"resume", "Stop", 0, 3, 4, true},
		{"subagent", "SubagentStop", 0, 3, 4, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, storage := newTestAgent(t, "full-access")
			a.Profile, a.HookSurface = storage, "ask"
			if tc.event == "SubagentStop" {
				a.HookSurface = "subagent"
			}
			a.Workspace.MaxAgentSteps = tc.limit
			t.Setenv("AI_AGENT", "")
			write := func(p, text string) {
				t.Helper()
				if err := os.WriteFile(p, []byte(text), 0600); err != nil {
					t.Fatal(err)
				}
			}
			write(filepath.Join(storage, "settings.json"), `{"experimental":{"hooks":true}}`)
			cmd := `cat >> checks; echo >> checks; echo '{"decision":"block","reason":"check the work"}'`
			if tc.name == "once" {
				cmd = `if [ ! -s checks ]; then echo '{"decision":"block","reason":"check the work"}'; fi; cat >> checks; echo >> checks`
			}
			data, err := json.Marshal(map[string]any{"hooks": map[string]any{tc.event: []any{map[string]any{"hooks": []any{map[string]string{"id": "gate", "type": "command", "command": cmd}}}}}})
			if err != nil {
				t.Fatal(err)
			}
			write(filepath.Join(storage, "hooks.json"), string(data))
			if _, err := profile.ChangeHookTrust(context.Background(), storage, a.Workspace.Root, true); err != nil {
				t.Fatal(err)
			}
			requests := 0
			ctx, cancel := context.WithCancelCause(context.Background())
			defer cancel(nil)
			interrupted := false
			a.Provider = turnFunc(func(_ context.Context, h []model.Message, _ []model.Tool, _ func(string)) (model.Message, error) {
				if requests > 0 {
					prev, note := h[len(h)-2], h[len(h)-1]
					if prev.Role != "assistant" || prev.Content != fmt.Sprintf("answer %d", requests) || note.Role != "user" || note.Content != fmt.Sprintf("<hook-context event=%q>\ncheck the work\n</hook-context>", tc.event) {
						t.Fatal(h)
					}
				}
				if tc.suspend && requests == 2 && !interrupted {
					interrupted = true
					cancel(ErrSessionClosing)
					return model.Message{}, context.Canceled
				}
				requests++
				if requests > tc.requests {
					t.Fatal("extra request", requests)
				}
				return model.Message{Role: "assistant", Content: fmt.Sprintf("answer %d", requests)}, nil
			})
			err = a.Run(ctx, "Check my answer")
			if tc.suspend {
				if !errors.Is(err, context.Canceled) || !a.Session.HasPendingTurn() {
					t.Fatal(err)
				}
				id := a.Session.ID()
				a.Session.Close()
				a.Session, err = session.OpenID(storage, a.Workspace.Root, id)
				if err != nil {
					t.Fatal(err)
				}
				err = a.ResumeRequest(context.Background())
			}
			if err != nil || requests != tc.requests {
				t.Fatal(requests, err)
			}
			raw, err := os.ReadFile(filepath.Join(a.Workspace.Root, "checks"))
			if tc.hooks == 0 {
				if !os.IsNotExist(err) {
					t.Fatal(err)
				}
			} else {
				if err != nil {
					t.Fatal(err)
				}
				lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
				if len(lines) != tc.hooks {
					t.Fatal(lines)
				}
				for i, line := range lines {
					var ev struct {
						Turn   uint64 `json:"fx_turn_id"`
						Agent  string `json:"agent_id"`
						Event  string `json:"hook_event_name"`
						Active *bool  `json:"stop_hook_active"`
						Last   string `json:"last_assistant_message"`
					}
					wantAgent := ""
					if tc.event == "SubagentStop" {
						wantAgent = a.Session.ID()
					}
					if err := json.Unmarshal([]byte(line), &ev); err != nil || ev.Turn == 0 || ev.Agent != wantAgent || ev.Event != tc.event || ev.Active == nil || *ev.Active != (i > 0) || ev.Last != fmt.Sprintf("answer %d", i+1) {
						t.Fatal(line, err)
					}
				}
			}
			var parts []string
			for i := 1; i <= tc.requests; i++ {
				parts = append(parts, fmt.Sprintf("answer %d", i))
			}
			if replies := a.Session.CopyReplies(); len(replies) != 1 || replies[0] != strings.Join(parts, "\n") || a.Session.HasPendingTurn() {
				t.Fatal(replies)
			}
		})
	}
}

type hookFixtureProvider struct{ turnFunc }

func (hookFixtureProvider) CallIdentity() (string, string) { return "chat", "fixture-model" }

type hookHTTPFailure struct{}

func (hookHTTPFailure) Error() string   { return "fixture provider refused the request" }
func (hookHTTPFailure) HTTPStatus() int { return 403 }

func TestModelRequestHooksAndStopFailure(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell fixture")
	}
	for _, failed := range []bool{false, true} {
		t.Run(fmt.Sprintf("terminal-failure-%t", failed), func(t *testing.T) {
			a, root := newTestAgent(t, "full-access")
			a.Profile = root
			t.Setenv("AI_AGENT", "")
			defs := map[string]any{}
			for _, event := range []string{"PreModelRequest", "PostModelRequest", "StopFailure", "Stop"} {
				defs[event] = []any{map[string]any{"hooks": []any{map[string]string{"id": event, "type": "command", "command": "cat >> events; echo >> events"}}}}
			}
			raw, err := json.Marshal(map[string]any{"hooks": defs})
			if err != nil {
				t.Fatal(err)
			}
			if err = os.WriteFile(filepath.Join(root, "hooks.json"), raw, 0600); err != nil {
				t.Fatal(err)
			}
			if err = os.WriteFile(filepath.Join(root, "settings.json"), []byte(`{"experimental":{"hooks":true}}`), 0600); err != nil {
				t.Fatal(err)
			}
			if _, err = profile.ChangeHookTrust(context.Background(), root, a.Workspace.Root, true); err != nil {
				t.Fatal(err)
			}
			sends := 0
			a.Provider = hookFixtureProvider{func(context.Context, []model.Message, []model.Tool, func(string)) (model.Message, error) {
				sends++
				if sends == 1 {
					return model.Message{}, &model.RetryFailure{Cause: "content_filter", Err: errors.New("filtered")}
				}
				if failed {
					return model.Message{}, hookHTTPFailure{}
				}
				input, output := int64(9), int64(4)
				return model.Message{Role: "assistant", Content: "done", Usage: &model.Usage{Input: &input, Output: &output}}, nil
			}}
			err = a.Run(context.Background(), "Say hi")
			if failed != errors.Is(err, hookHTTPFailure{}) || !failed && err != nil || sends != 2 {
				t.Fatal(err, sends)
			}
			raw, err = os.ReadFile(filepath.Join(a.Workspace.Root, "events"))
			if err != nil {
				t.Fatal(err)
			}
			lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
			want := []string{"PreModelRequest", "PostModelRequest", "PreModelRequest", "PostModelRequest", "Stop"}
			if failed {
				want[4] = "StopFailure"
			}
			if len(lines) != len(want) {
				t.Fatal(lines)
			}
			var firstTurn any
			for i, line := range lines {
				var ev map[string]any
				if json.Unmarshal([]byte(line), &ev) != nil || ev["hook_event_name"] != want[i] {
					t.Fatal(i, line)
				}
				if i == 0 {
					firstTurn = ev["fx_turn_id"]
				}
				if firstTurn == nil || ev["fx_turn_id"] != firstTurn {
					t.Fatalf("inconsistent hook turn IDs: %v", lines)
				}
				if i < 4 && ev["model"] != "fixture-model" {
					t.Fatal(ev)
				}
				switch want[i] {
				case "PreModelRequest":
					if ev["message_count"] != float64(1) {
						t.Fatal(ev)
					}
				case "PostModelRequest":
					if i == 1 || failed {
						if ev["outcome"] != "failed" || ev["input_tokens"] != nil || ev["output_tokens"] != nil {
							t.Fatal(ev)
						}
					} else if ev["outcome"] != "completed" || ev["input_tokens"] != float64(9) || ev["output_tokens"] != float64(4) {
						t.Fatal(ev)
					}
				case "StopFailure":
					if ev["status"] != float64(403) || ev["error"] != (hookHTTPFailure{}).Error() {
						t.Fatal(ev)
					}
				}
			}
		})
	}
}
