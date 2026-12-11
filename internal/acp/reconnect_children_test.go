package acp

import (
	"gx/internal/debugtrace"

	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"gx/internal/agent"
	"gx/internal/model"
	"gx/internal/profile"
	"gx/internal/session"
	"gx/internal/workspace"
)

type reconnectModel func([]model.Message, []model.Tool) model.Message

func (f reconnectModel) Turn(_ context.Context, h []model.Message, tools []model.Tool, _ func(string)) (model.Message, error) {
	return f(h, tools), nil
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
			type observed struct {
				content string
				tools   []string
			}
			results := map[string]chan observed{"editor": make(chan observed, 1), "other": make(chan observed, 1)}
			call := func(name, args string) model.Message {
				return model.Message{Role: "assistant", Calls: []model.Call{{ID: name, Name: name, Arguments: args}}}
			}
			parent := reconnectModel(func(h []model.Message, _ []model.Tool) model.Message {
				if h[len(h)-1].Content == "delegate" {
					var calls []model.Call
					for _, name := range []string{"editor", "other"} {
						args := `{"request":{"action":"message","agent":"` + name + `","message":"` + name + `"}}`
						calls = append(calls, model.Call{ID: name, Name: "subagent", Arguments: args})
					}
					return model.Message{Role: "assistant", Calls: calls}
				}
				return model.Message{Role: "assistant", Content: "done"}
			})
			child := reconnectModel(func(h []model.Message, tools []model.Tool) model.Message {
				last := h[len(h)-1]
				if last.Role == "tool" {
					var names []string
					for _, tool := range tools {
						names = append(names, tool.Name)
					}
					if name, retry := strings.CutPrefix(last.ToolCallID, "retry-"); retry {
						results[name] <- observed{last.Content, names}
					} else {
						results[last.ToolCallID] <- observed{last.Content, names}
						next := call("mcp_added_echo", `{"tag":"later-call"}`)
						next.Calls[0].ID = "retry-" + last.ToolCallID
						return next
					}
					return model.Message{Role: "assistant", Content: "checked"}
				}
				name := last.Content
				if strings.Contains(name, "editor") {
					name = "editor"
				} else {
					name = "other"
				}
				answer := call("mcp_"+name+"_echo", `{"tag":"kept-call"}`)
				answer.Calls[0].ID = name
				return answer
			})
			var output, trace bytes.Buffer
			s := server{trace: debugtrace.Trace{Out: &trace}, initialized: true, out: json.NewEncoder(&output), opts: Options{Storage: store}}
			s.opts.Open = func(_ context.Context, cwd, _ string) (*agent.Agent, error) {
				w, err := workspace.Open(cwd, "")
				if err != nil {
					return nil, err
				}
				ss, err := session.Open(store, cwd, false)
				if err != nil {
					return nil, err
				}
				return &agent.Agent{Profile: store, HookSurface: "acp", Mode: "full-access", Workspace: w, Session: ss, Provider: parent, ChildProvider: func(agent.Provider, profile.AgentProfile) (agent.Provider, string) { return child, "fixture" }}, nil
			}
			defer s.endSession("exit", nil)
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
			editor := func(name, mode string) object {
				env := []object{{"name": "EXPECTED_DIR", "value": root}, {"name": "WIRE", "value": wire + name}, {"name": "WIRE_PER_PROCESS", "value": "1"}, {"name": "RELEASE", "value": release}, {"name": "MODE", "value": mode}}
				return object{"name": name, "command": python, "args": []string{script}, "env": env, "_meta": object{"fx": object{"shared": false}}}
			}
			params := object{"cwd": root, "mcpServers": []object{editor("editor", "parallel-shell"), editor("other", "parallel-shell")}}
			params["sessionId"] = request("session/new", params).(object)["sessionId"]
			prompt := func(text string) {
				request("session/prompt", object{"sessionId": params["sessionId"], "prompt": []object{{"type": "text", "text": text}}})
			}
			prompt("delegate")
			// Each child opens its own copy of each editor server. On Windows two
			// processes appending the same log can overwrite a method entry.
			methods := func(name string) string {
				t.Helper()
				paths, err := filepath.Glob(wire + name + ".*")
				if err != nil {
					t.Fatal(err)
				}
				var all strings.Builder
				for _, path := range paths {
					data, err := os.ReadFile(path)
					if err != nil {
						t.Fatal(err)
					}
					all.Write(data)
				}
				return all.String()
			}
			deadline := time.Now().Add(10 * time.Second)
			for {
				left, right := methods("editor"), methods("other")
				if strings.Contains(left, "tools/call") && strings.Contains(right, "tools/call") {
					break
				}
				select {
				case got := <-results["editor"]:
					t.Fatalf("editor tool returned before reconnect: %s (tools %v)", got.content, got.tools)
				case got := <-results["other"]:
					t.Fatalf("other tool returned before reconnect: %s (tools %v)", got.content, got.tools)
				default:
				}
				if time.Now().After(deadline) {
					t.Fatalf("expected two live MCP calls: %s / %s", left, right)
				}
				time.Sleep(10 * time.Millisecond)
			}
			kept, stopped := "editor", "other"
			if !keep {
				kept, stopped = stopped, kept
			}
			processLogs := func() []string {
				t.Helper()
				paths, err := filepath.Glob(wire + kept + ".*")
				if err != nil {
					t.Fatal(err)
				}
				return slices.DeleteFunc(paths, func(path string) bool {
					_, err := strconv.Atoi(strings.TrimPrefix(path, wire+kept+"."))
					return err != nil
				})
			}
			originalProcesses := processLogs()
			if len(originalProcesses) == 0 {
				t.Fatal("missing original server process")
			}
			next := []object{editor(kept, "parallel-shell"), editor("added", "modern")}
			if keep {
				next = append(next, editor(stopped, "modern"))
			}
			params["mcpServers"] = next
			request(method, params)
			if !strings.Contains(trace.String(), fmt.Sprintf("event=reload_mcp_in_place session=%s reason=subagents_working", params["sessionId"])) {
				t.Fatalf("missing in-place reload trace: %s", trace.String())
			}
			if !strings.Contains(output.String(), `"stopReason":"cancelled"`) {
				t.Fatalf("original prompt did not end as cancelled: %s", output.String())
			}
			if s.active.busy() || !s.active.a.EditorChildrenWorking() {
				t.Fatal("unexpected parent or child state after reload")
			}
			wait := func(name string) observed {
				t.Helper()
				select {
				case got := <-results[name]:
					return got
				case <-time.After(5 * time.Second):
					t.Fatalf("child %s did not finish", name)
					return observed{}
				}
			}
			got := wait(stopped)
			if !strings.Contains(got.content, "cancelled") || slices.Contains(got.tools, "mcp_added_echo") || slices.Contains(got.tools, "mcp_"+stopped+"_echo") {
				t.Fatalf("wrong result or catalog after cancellation: %v", got)
			}
			if err := os.WriteFile(release, nil, 0600); err != nil {
				t.Fatal(err)
			}
			got = wait(kept)
			if !strings.Contains(got.content, "kept-call") || slices.Contains(got.tools, "mcp_added_echo") {
				t.Fatal(got)
			}
			for _, name := range []string{stopped, kept} {
				got := wait(name)
				if !strings.Contains(got.content, "mcp_added_echo is not available to this work: the session's MCP servers changed after it began.") {
					t.Fatalf("%s accessed changed inventory: %s", name, got.content)
				}
			}
			prompt("collect the reports")
			select {
			case <-s.active.done:
			case <-time.After(5 * time.Second):
				t.Fatal("new prompt did not drain the retained host")
			}
			if current := processLogs(); !slices.Equal(originalProcesses, current) {
				t.Fatalf("reload restarted unchanged MCP server: %v -> %v", originalProcesses, current)
			}
			for _, name := range []string{kept, stopped} {
				log := methods(name)
				if strings.Count(log, "tools/call") != 1 {
					t.Fatal(log)
				}
			}
		})
	}
}

type waitingChild struct{ started chan struct{} }

func (p waitingChild) Turn(ctx context.Context, _ []model.Message, _ []model.Tool, _ func(string)) (model.Message, error) {
	close(p.started)
	<-ctx.Done()
	return model.Message{}, ctx.Err()
}

func TestLeavingSessionCancelsDelegatedWork(t *testing.T) {
	for _, method := range []string{"session/close", "session/new", "close after reconnect"} {
		t.Run(method, func(t *testing.T) {
			root, store := t.TempDir(), t.TempDir()
			started := make(chan struct{})
			parent := reconnectModel(func(history []model.Message, _ []model.Tool) model.Message {
				if history[len(history)-1].Role == "user" {
					return model.Message{Role: "assistant", Calls: []model.Call{{ID: "work", Name: "subagent", Arguments: `{"request":{"action":"message","agent":"helper","message":"work"}}`}}}
				}
				return model.Message{Role: "assistant", Content: "waiting"}
			})
			var output bytes.Buffer
			s := server{initialized: true, out: json.NewEncoder(&output), opts: Options{Storage: store}}
			s.opts.Open = func(_ context.Context, cwd, id string) (*agent.Agent, error) {
				w, err := workspace.Open(cwd, "")
				if err != nil {
					return nil, err
				}
				ss, err := session.Open(store, cwd, false)
				if err != nil {
					return nil, err
				}
				return &agent.Agent{Profile: store, HookSurface: "acp", Mode: "full-access", Workspace: w, Session: ss, Provider: parent, ChildProvider: func(agent.Provider, profile.AgentProfile) (agent.Provider, string) {
					return waitingChild{started}, "fixture"
				}}, nil
			}
			defer s.endSession("exit", nil)
			call := func(method string, params object) any {
				t.Helper()
				raw, err := json.Marshal(params)
				if err != nil {
					t.Fatal(err)
				}
				v, issue := s.dispatch(context.Background(), packet{ID: json.RawMessage("1"), Method: method, Params: raw})
				if issue != nil {
					t.Fatal(issue)
				}
				return v
			}
			id := call("session/new", object{"cwd": root}).(object)["sessionId"].(string)
			call("session/prompt", object{"sessionId": id, "prompt": []object{{"type": "text", "text": "delegate"}}})
			select {
			case <-started:
			case <-time.After(5 * time.Second):
				t.Fatal("child did not start")
			}
			switch method {
			case "session/close":
				call(method, object{"sessionId": id})
			case "session/new":
				call(method, object{"cwd": root})
			case "close after reconnect":
				call("session/resume", object{"sessionId": id})
				if !s.active.a.EditorChildrenWorking() {
					t.Fatal("reconnect did not retain child")
				}
				call("session/close", object{"sessionId": id})
			}
			if !strings.Contains(output.String(), `"stopReason":"cancelled"`) {
				t.Fatal("prompt did not return cancelled")
			}
			saved, err := session.OpenStoredID(store, root, id)
			if err != nil {
				t.Fatal(err)
			}
			defer saved.Close()
			if tasks, reports := saved.PendingChildTasks(), saved.PendingChildReports(); len(tasks) != 0 || len(reports) != 0 {
				t.Fatalf("closed session still owes child work: tasks=%v reports=%v", tasks, reports)
			}
			child, err := saved.OpenChild("helper")
			if err != nil {
				t.Fatal(err)
			}
			defer child.Close()
			if got := child.CurrentChildWork(); got.Outcome != "cancelled" {
				t.Fatalf("child work after close: %+v", got)
			}
		})
	}
}

type heldReport struct{ started, release chan struct{} }

func (p heldReport) Turn(ctx context.Context, _ []model.Message, _ []model.Tool, _ func(string)) (model.Message, error) {
	close(p.started)
	select {
	case <-p.release:
		return model.Message{Role: "assistant", Content: "late child completion"}, nil
	case <-ctx.Done():
		return model.Message{}, ctx.Err()
	}
}

func openDelegationTestEditor(t *testing.T, mode string, parent, child agent.Provider, output *bytes.Buffer) (*server, func(string, object) any, string) {
	t.Helper()
	store, root := t.TempDir(), t.TempDir()
	s := &server{initialized: true, out: json.NewEncoder(output), opts: Options{Storage: store}}
	s.opts.Open = func(_ context.Context, cwd, id string) (*agent.Agent, error) {
		w, err := workspace.Open(cwd, "")
		if err != nil {
			return nil, err
		}
		ss, err := session.Open(store, cwd, false)
		if err != nil {
			return nil, err
		}
		return &agent.Agent{Profile: store, HookSurface: "acp", Mode: mode, Workspace: w, Session: ss, Provider: parent, ChildProvider: func(agent.Provider, profile.AgentProfile) (agent.Provider, string) { return child, "fixture" }}, nil
	}
	t.Cleanup(func() { s.endSession("exit", nil) })
	call := func(method string, params object) any {
		t.Helper()
		raw, _ := json.Marshal(params)
		result, issue := s.dispatch(context.Background(), packet{ID: json.RawMessage("1"), Method: method, Params: raw})
		if issue != nil {
			t.Fatal(method, issue)
		}
		return result
	}
	id := call("session/new", object{"cwd": root}).(object)["sessionId"].(string)
	return s, call, id
}

func TestCancelledEditorPromptDeliversLateChildReport(t *testing.T) {
	held := heldReport{make(chan struct{}), make(chan struct{})}
	var prompts []string
	parent := reconnectModel(func(h []model.Message, _ []model.Tool) model.Message {
		last := h[len(h)-1]
		if last.Role == "user" {
			prompts = append(prompts, last.Content)
		}
		if last.Content == "delegate" {
			return model.Message{Role: "assistant", Calls: []model.Call{{ID: "work", Name: "subagent", Arguments: `{"request":{"action":"message","agent":"helper","message":"wait and report"}}`}}}
		}
		return model.Message{Role: "assistant", Content: "done"}
	})
	var output bytes.Buffer
	s, call, id := openDelegationTestEditor(t, "full-access", parent, held, &output)
	prompt := func(text string) {
		call("session/prompt", object{"sessionId": id, "prompt": []object{{"type": "text", "text": text}}})
	}
	prompt("delegate")
	select {
	case <-held.started:
	case <-time.After(5 * time.Second):
		t.Fatal("child did not start")
	}
	call("session/cancel", object{"sessionId": id})
	s.workers.Wait()
	if !strings.Contains(output.String(), `"stopReason":"cancelled"`) || !s.active.a.EditorChildrenWorking() {
		t.Fatal("cancelling the prompt also stopped the child")
	}
	call("session/cancel", object{"sessionId": id})
	close(held.release)
	prompt("follow up")
	s.workers.Wait()
	if len(prompts) != 3 || prompts[1] != "follow up" || !strings.Contains(prompts[2], "late child completion") {
		t.Fatalf("unexpected parent prompts: %q", prompts)
	}
}

type approvalNoteModel struct{ waiting chan struct{} }

func (m approvalNoteModel) Turn(ctx context.Context, h []model.Message, _ []model.Tool, _ func(string)) (model.Message, error) {
	last := h[len(h)-1]
	if last.Content == "delegate" {
		return model.Message{Role: "assistant", Calls: []model.Call{{ID: "request", Name: "subagent", Arguments: `{"request":{"action":"message","agent":"writer","message":"write a file"}}`}}}, nil
	}
	if last.Role == "user" && strings.Contains(last.Content, "I wait for your approval") {
		close(m.waiting)
		<-ctx.Done()
		return model.Message{}, ctx.Err()
	}
	return model.Message{Role: "assistant", Content: "done"}, nil
}

func TestEditorReloadInterruptsChildApprovalAfterPromptCancellation(t *testing.T) {
	path := "untouched"
	args, _ := json.Marshal(object{"path": path, "content": "unexpected"})
	child := reconnectModel(func(h []model.Message, _ []model.Tool) model.Message {
		if h[len(h)-1].Role == "tool" {
			return model.Message{Role: "assistant", Content: "done"}
		}
		return model.Message{Role: "assistant", Calls: []model.Call{{ID: "write", Name: "write_file", Arguments: string(args)}}}
	})
	parent := approvalNoteModel{make(chan struct{})}
	var output, trace bytes.Buffer
	s, call, id := openDelegationTestEditor(t, "ask", parent, child, &output)
	s.trace = debugtrace.Trace{Out: &trace}
	call("session/prompt", object{"sessionId": id, "prompt": []object{{"type": "text", "text": "delegate"}}})
	select {
	case <-parent.waiting:
	case <-time.After(5 * time.Second):
		t.Fatal("child did not request approval")
	}
	call("session/cancel", object{"sessionId": id})
	s.workers.Wait()
	if !s.active.a.EditorChildrenWorking() {
		t.Fatal("approval lost on cancel")
	}
	call("session/load", object{"sessionId": id})
	if s.active.a.EditorChildrenWorking() {
		t.Fatal("approval survived reload")
	}
	reports := s.active.a.Session.PendingChildReports()
	if len(reports) != 1 || !strings.Contains(reports[0], `"outcome":"interrupted"`) || !strings.Contains(trace.String(), "count=1") {
		t.Fatalf("reports %q, trace %q", reports, trace.String())
	}
	if _, err := os.Stat(filepath.Join(s.active.a.Workspace.Root, path)); !os.IsNotExist(err) {
		t.Fatalf("unapproved file: %v", err)
	}
}
