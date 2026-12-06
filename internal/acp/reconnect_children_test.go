package acp

import (
	"bytes"
	"context"
	"encoding/json"

	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gx/internal/agent"
	"gx/internal/model"
	"gx/internal/profile"
	"gx/internal/session"
	"gx/internal/workspace"
)

type reconnectModel func([]model.Message) model.Message

func (f reconnectModel) Turn(_ context.Context, h []model.Message, _ []model.Tool, _ func(string)) (model.Message, error) {
	return f(h), nil
}

func TestReconnectDuringDelegatedMCPCall(t *testing.T) {
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip(err)
	}
	script, err := filepath.Abs("../../tests/integration/mcp_stdio.py")
	if err != nil {
		t.Fatal(err)
	}
	for _, keep := range []bool{true, false} {
		method := "session/resume"
		if !keep {
			method = "session/load"
		}
		t.Run(method, func(t *testing.T) {
			root, store := t.TempDir(), t.TempDir()
			wire, release := filepath.Join(store, "wire"), filepath.Join(store, "release")
			result := make(chan string, 1)
			call := func(name, args string) model.Message {
				return model.Message{Role: "assistant", Calls: []model.Call{{ID: name, Name: name, Arguments: args}}}
			}
			parent := reconnectModel(func(h []model.Message) model.Message {
				if h[len(h)-1].Content == "delegate" {
					return call("subagent", `{"request":{"action":"message","agent":"helper","message":"run the tool"}}`)
				}
				return model.Message{Role: "assistant", Content: "done"}
			})
			child := reconnectModel(func(h []model.Message) model.Message {
				last := h[len(h)-1]
				if last.Role == "tool" {
					result <- last.Content
					return model.Message{Role: "assistant", Content: "checked"}
				}
				return call("mcp_editor_echo", `{"tag":"kept-call"}`)
			})
			var output bytes.Buffer
			s := server{initialized: true, out: json.NewEncoder(&output), opts: Options{Storage: store}}
			s.opts.Open = func(_ context.Context, cwd, _ string) (*agent.Agent, error) {
				w, err := workspace.Open(cwd, "")
				if err != nil {
					return nil, err
				}
				ss, err := session.Open(store, cwd, false)
				if err != nil {
					return nil, err
				}
				return &agent.Agent{Profile: store, HookSurface: "acp", Mode: "full-access", Workspace: w, Session: ss, Provider: parent, ChildProvider: func(profile.AgentProfile) (agent.Provider, string) { return child, "fixture" }}, nil
			}
			defer s.endSession("exit")
			request := func(method string, params object) any {
				t.Helper()
				raw, err := json.Marshal(params)
				if err != nil {
					t.Fatal(err)
				}
				r, issue := s.dispatch(context.Background(), packet{ID: json.RawMessage(`1`), Method: method, Params: raw})
				if issue != nil {
					t.Fatal(method, issue)
				}
				return r
			}
			env := []object{}
			for name, value := range map[string]string{"EXPECTED_DIR": root, "WIRE": wire, "RELEASE": release, "MODE": "parallel-shell"} {
				env = append(env, object{"name": name, "value": value})
			}
			editor := object{"name": "editor", "command": python, "args": []string{script}, "env": env, "_meta": object{"fx": object{"shared": false}}}
			params := object{"cwd": root, "mcpServers": []object{editor}}
			params["sessionId"] = request("session/new", params).(object)["sessionId"]
			prompt := func(text string) {
				request("session/prompt", object{"sessionId": params["sessionId"], "prompt": []object{{"type": "text", "text": text}}})
			}
			prompt("delegate")
			deadline := time.Now().Add(10 * time.Second)
			for {
				log, _ := os.ReadFile(wire)
				if strings.Contains(string(log), "tools/call") {
					break
				}
				if time.Now().After(deadline) {
					t.Fatalf("child never called tool: %s", log)
				}
				time.Sleep(10 * time.Millisecond)
			}
			if !keep {
				params["mcpServers"] = []object{}
			}
			request(method, params)
			if !strings.Contains(output.String(), `"stopReason":"cancelled"`) {
				t.Fatalf("original prompt did not end as cancelled: %s", output.String())
			}
			if s.active.busy() || s.active.a.EditorChildrenWorking() != keep {
				t.Fatal("unexpected parent or child state after reload")
			}
			if err := os.WriteFile(release, nil, 0600); err != nil {
				t.Fatal(err)
			}
			if keep {
				select {
				case got := <-result:
					if !strings.Contains(got, "kept-call") {
						t.Fatal(got)
					}
				case <-time.After(5 * time.Second):
					t.Fatal("child failed to finish the original call")
				}
				prompt("collect the report")
				select {
				case <-s.active.done:
				case <-time.After(5 * time.Second):
					t.Fatal("new prompt did not drain the retained host")
				}
			}
			log, err := os.ReadFile(wire)
			if err != nil || strings.Count(string(log), "tools/call") != 1 {
				t.Fatal(string(log), err)
			}
		})
	}
}
