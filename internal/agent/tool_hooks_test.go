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
	"gx/internal/session"
)

func TestReadFileLifecycleHooks(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell fixture")
	}
	const after = `cat >> post.jsonl; echo '{"hookSpecificOutput":{"additionalContext":"audit note","updatedToolOutput":"hook replacement"}}'`
	for _, tc := range []struct {
		name, pre string
		denied    bool
	}{
		{"deny", "echo 'private module' >&2; exit 2", true},
		{"rewrite", `echo '{"hookSpecificOutput":{"permissionDecision":"allow","updatedInput":{"path":"other.mod"}}}'`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, storage := newTestAgent(t, "ask")
			a.Profile, a.HookSurface = storage, "ask"
			t.Setenv("AI_AGENT", "")
			write := func(path, text string) {
				t.Helper()
				if err := os.WriteFile(path, []byte(text), 0600); err != nil {
					t.Fatal(err)
				}
			}
			write(filepath.Join(storage, "settings.json"), `{"experimental":{"hooks":true}}`)
			def := map[string]any{}
			for event, cmd := range map[string]string{"PreToolUse": tc.pre, "PostToolUse": after} {
				def[event] = []any{map[string]any{"matcher": "Read", "hooks": []any{map[string]string{"type": "command", "id": event, "command": cmd}}}}
			}
			raw, err := json.Marshal(map[string]any{"hooks": def})
			if err != nil {
				t.Fatal(err)
			}
			write(filepath.Join(storage, "hooks.json"), string(raw))
			write(filepath.Join(a.Workspace.Root, "other.mod"), "module rewritten\n")
			if _, err := profile.ChangeHookTrust(context.Background(), storage, a.Workspace.Root, true); err != nil {
				t.Fatal(err)
			}
			first := true
			a.Provider = turnFunc(func(ctx context.Context, h []model.Message, _ []model.Tool, _ func(string)) (model.Message, error) {
				if first {
					first = false
					return model.Message{Role: "assistant", Calls: []model.Call{toolCall("check", "read_file", map[string]string{"path": "go.mod"})}}, nil
				}
				last := h[len(h)-1]
				if tc.denied {
					if last.Role != "tool" || !strings.Contains(last.Content, "private module") {
						t.Fatal(last)
					}
				} else if last.Role != "user" || !strings.Contains(last.Content, "audit note") || h[len(h)-2].Role != "tool" || h[len(h)-2].Content != "hook replacement" {
					t.Fatal(last)
				}
				return model.Message{Role: "assistant", Content: "done"}, nil
			})
			if err := a.Run(context.Background(), "Read go.mod."); err != nil {
				t.Fatal(err)
			}
			ops := a.Session.Operations()
			if len(ops) != 1 {
				t.Fatal(ops)
			}
			post, err := os.ReadFile(filepath.Join(a.Workspace.Root, "post.jsonl"))
			if tc.denied {
				if ops[0].Status != "denied" || !os.IsNotExist(err) {
					t.Fatal(ops, err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			var payload struct {
				Turn     uint64            `json:"fx_turn_id"`
				Event    string            `json:"hook_event_name"`
				ID       string            `json:"tool_use_id"`
				Response string            `json:"tool_response"`
				Input    map[string]string `json:"tool_input"`
			}
			if err := json.Unmarshal(post, &payload); err != nil || payload.Turn == 0 || payload.Event != "PostToolUse" || payload.ID != "check" || payload.Input["path"] != "other.mod" || !strings.Contains(payload.Response, "module rewritten") {
				t.Fatal(string(post), err)
			}
			if ops[0].FullFileView || ops[0].Result != "hook replacement" {
				t.Fatal(ops)
			}
			if _, err := a.Session.ToolResult(session.ResultHandle(payload.Response)); err == nil {
				t.Fatal("replaced read was available through a result handle")
			}

		})
	}
}

func TestHookRequestedApprovalAndFailedRead(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell fixture")
	}
	a, storage := newTestAgent(t, "full-access")
	a.Profile, a.HookSurface = storage, "ask"
	t.Setenv("AI_AGENT", "")
	write := func(p, s string) {
		t.Helper()
		if err := os.WriteFile(p, []byte(s), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(storage, "settings.json"), `{"experimental":{"hooks":true}}`)
	write(filepath.Join(storage, "hooks.json"), `{"hooks":{"PreToolUse":[{"matcher":"Read","hooks":[{"type":"command","id":"ask","command":"echo '{\"hookSpecificOutput\":{\"permissionDecision\":\"ask\"}}'"}]}],"PostToolUseFailure":[{"matcher":"Read","hooks":[{"type":"command","id":"stop","command":"cat > failure.json; echo '{\"continue\":false,\"stopReason\":\"inspection required\"}'"}]}]}}`)
	if _, err := profile.ChangeHookTrust(context.Background(), storage, a.Workspace.Root, true); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(a.Workspace.Root, "target")
	write(path, "before")
	prompts := 0
	a.Confirm = func(context.Context, ApprovalPrompt) (string, error) { prompts++; return "y", os.Remove(path) }
	requests := 0
	a.Provider = turnFunc(func(context.Context, []model.Message, []model.Tool, func(string)) (model.Message, error) {
		requests++
		if requests != 1 {
			t.Fatal("provider called after stop")
		}
		return model.Message{Role: "assistant", Calls: []model.Call{toolCall("failure", "read_file", map[string]string{"path": "target"})}}, nil
	})
	var notice string
	a.HookNotice = func(_ string, msg string) { notice = msg }
	if err := a.Run(context.Background(), "Read target"); err != nil {
		t.Fatal(err)
	}
	if prompts != 1 || notice != "A hook ended the turn: inspection required" {
		t.Fatal(prompts, notice)
	}
	raw, err := os.ReadFile(filepath.Join(a.Workspace.Root, "failure.json"))
	var event struct {
		Event     string `json:"hook_event_name"`
		Error     string
		Interrupt *bool `json:"is_interrupt"`
	}
	if err != nil || json.Unmarshal(raw, &event) != nil || event.Event != "PostToolUseFailure" || event.Error == "" || event.Interrupt == nil || *event.Interrupt {
		t.Fatal(string(raw), err)
	}
}

func TestHookInputDepthForDirectAndCarriedReads(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell fixture")
	}
	for _, tc := range []struct {
		name    string
		carried bool
		depth   int
		want    string
	}{
		{"carried-too-deep", true, 256, "original"}, {"carried-at-limit", true, 255, "rewritten"}, {"direct-at-limit", false, 256, "rewritten"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, storage := newTestAgent(t, "full-access")
			a.Profile = storage
			t.Setenv("AI_AGENT", "")
			write := func(p, s string) {
				t.Helper()
				if err := os.WriteFile(p, []byte(s), 0600); err != nil {
					t.Fatal(err)
				}
			}
			write(filepath.Join(storage, "settings.json"), `{"experimental":{"hooks":true}}`)
			write(filepath.Join(a.Workspace.Root, "a"), "original")
			write(filepath.Join(a.Workspace.Root, "b"), "rewritten")
			command := `echo '{"hookSpecificOutput":{"updatedInput":{"path":"b","depth":` + strings.Repeat("[", tc.depth-1) + "0" + strings.Repeat("]", tc.depth-1) + `}}}'`
			raw, err := json.Marshal(map[string]any{"hooks": map[string]any{"PreToolUse": []any{map[string]any{"matcher": "Read", "hooks": []any{map[string]string{"id": "rewrite", "type": "command", "command": command}}}}}})
			if err != nil {
				t.Fatal(err)
			}
			write(filepath.Join(storage, "hooks.json"), string(raw))
			if _, err := profile.ChangeHookTrust(context.Background(), storage, a.Workspace.Root, true); err != nil {
				t.Fatal(err)
			}
			call := toolCall("depth", "read_file", map[string]string{"path": "a"})
			if tc.carried {
				call.Name = "toolbox"
				call.Arguments = `{"run":"read_file","arguments":{"path":"a"}}`
			}
			a.Provider = scripted(t, []model.Call{call}, nil)
			if err := a.Run(context.Background(), "read a"); err != nil {
				t.Fatal(err)
			}
			ops := a.Session.Operations()
			if len(ops) != 1 || ops[0].Status != "completed" || !strings.Contains(ops[0].Result, tc.want) {
				t.Fatal(ops)
			}
		})
	}
}
