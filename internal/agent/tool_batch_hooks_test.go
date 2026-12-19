package agent

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"

	"gx/internal/model"
	"gx/internal/profile"
	"gx/internal/session"
)

func TestPostToolBatch(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell fixture")
	}
	for _, tc := range []struct {
		name                   string
		batchStop, earlierStop bool
	}{
		{"continue", false, false}, {"stop", true, false}, {"first-stop-wins", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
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
			write(filepath.Join(a.Workspace.Root, "after"), "file body")
			reply := func(note, stop string) string {
				answer := map[string]any{"hookSpecificOutput": map[string]any{"additionalContext": note}}
				if stop != "" {
					answer["continue"] = false
					answer["stopReason"] = stop
				}
				b, err := json.Marshal(answer)
				if err != nil {
					t.Fatal(err)
				}
				return "echo '" + string(b) + "'"
			}
			batchStop, toolStop := "", ""
			if tc.batchStop {
				batchStop = "batch stop"
			}
			if tc.earlierStop {
				toolStop = "tool stop"
			}
			defs := map[string]any{}
			group := func(event, command string) {
				defs[event] = []any{map[string]any{"hooks": []any{map[string]string{"type": "command", "id": event, "command": command}}}}
			}
			group("PreToolUse", `echo '{"hookSpecificOutput":{"updatedInput":{"path":"after"},"additionalContext":"before read"}}'`)
			group("PostToolUse", "echo ran >> executions; "+reply("after read", toolStop))
			group("PostToolBatch", "test \"$(wc -l < executions)\" -eq 2 || exit 1; cat >> batch; echo >> batch; "+reply("batch checked", batchStop))
			raw, err := json.Marshal(map[string]any{"hooks": defs})
			if err != nil {
				t.Fatal(err)
			}
			write(filepath.Join(storage, "hooks.json"), string(raw))
			if _, err := profile.ChangeHookTrust(context.Background(), storage, a.Workspace.Root, true); err != nil {
				t.Fatal(err)
			}
			calls := []model.Call{toolCall("one", "read_file", map[string]string{"path": "first"}), {ID: "two", Name: "toolbox", Arguments: `{"run":"read_file","arguments":{"path":"second"}}`}, {ID: "bad", Name: "read_file", Arguments: "[]", ArgumentError: "invalid object"}}
			const batchNote = "<hook-context event=\"PostToolBatch\">\nbatch checked\n</hook-context>"
			checkNotes := func(h []model.Message) {
				t.Helper()
				i := len(h) - 1
				for i >= 0 && h[i].Content != batchNote {
					i--
				}
				if i < 7 {
					t.Fatal(h)
				}
				for j, want := range []string{"before read", "before read", "after read", "after read", "batch checked"} {
					m := h[i-4+j]
					if m.Role != "user" || !strings.Contains(m.Content, want) {
						t.Fatal(h)
					}
				}
				for j, c := range calls {
					m := h[i-7+j]
					if m.Role != "tool" || m.ToolCallID != c.ID {
						t.Fatal(h)
					}
				}
			}
			requests := 0
			a.Provider = turnFunc(func(_ context.Context, h []model.Message, _ []model.Tool, _ func(string)) (model.Message, error) {
				requests++
				if requests == 1 {
					return model.Message{Role: "assistant", Calls: calls}, nil
				}
				if tc.batchStop || requests != 2 {
					t.Fatal("unexpected provider request", requests)
				}
				checkNotes(h)
				return model.Message{Role: "assistant", Content: "done"}, nil
			})
			var notice string
			a.HookNotice = func(_, msg string) { notice = msg }
			if err := a.Run(context.Background(), "Read both files"); err != nil {
				t.Fatal(err)
			}
			if tc.batchStop {
				want := batchStop
				if tc.earlierStop {
					want = toolStop
				}
				if notice != "A hook ended the turn: "+want {
					t.Fatal(notice)
				}
			}
			data, err := os.ReadFile(filepath.Join(a.Workspace.Root, "batch"))
			if err != nil {
				t.Fatal(err)
			}
			var in struct {
				Event string `json:"hook_event_name"`
				Calls []struct {
					Name  string         `json:"tool_name"`
					ID    string         `json:"tool_use_id"`
					Input map[string]any `json:"tool_input"`
				} `json:"tool_calls"`
			}
			if err := json.Unmarshal(data, &in); err != nil || in.Event != "PostToolBatch" || len(in.Calls) != 3 {
				t.Fatal(string(data), err)
			}
			for i, c := range in.Calls {
				want := map[string]any{"path": "after"}
				if i == 2 {
					want = map[string]any{}
				}
				if c.ID != calls[i].ID || c.Name != "read_file" || !reflect.DeepEqual(c.Input, want) {
					t.Fatal(c)
				}
			}
			id := a.Session.ID()
			a.Session.Close()
			s, err := session.OpenID(storage, a.Workspace.Root, id)
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			checkNotes(s.ContextMessages())
		})
	}
}
