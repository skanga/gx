package acp

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"gx/internal/agent"
	"gx/internal/model"
	"gx/internal/session"
	"gx/internal/workspace"
)

func TestEditorObservesToolApproval(t *testing.T) {
	for _, tc := range []struct {
		option, outcome, decision string
		capture                   bool
	}{
		{"allow_once", "accepted", "once", false},
		{"allow_always", "accepted", "always", true},
		{"reject_once", "denied", "deny", true},
		{"cancelled_reply", "denied", "deny", false},
		{"wrong_case", "denied", "deny", false},
		{"duplicate", "denied", "deny", false},
		{"allow_forever", "denied", "deny", false},
		{"cancel", "cancelled", "", false},
	} {
		t.Run(tc.option, func(t *testing.T) {
			root, storage := t.TempDir(), t.TempDir()
			const args = `{"path":"sample.txt"}`
			if err := os.WriteFile(filepath.Join(root, "sample.txt"), []byte("file contents"), 0600); err != nil {
				t.Fatal(err)
			}
			fixture := reconnectModel(func(h []model.Message, _ []model.Tool) model.Message {
				if h[len(h)-1].Role == "user" {
					return model.Message{Role: "assistant", Calls: []model.Call{{ID: "read", Name: "read_file", Arguments: args}}}
				}
				return model.Message{Role: "assistant", Content: "done"}
			})
			write, read, _ := observerTestEditor(t, root, storage, "ask", fixture)
			write(object{"id": "init", "method": "initialize", "params": object{"protocolVersion": 1}})
			if m := read(); m["error"] != nil {
				t.Fatal(m)
			}
			write(object{"id": "new", "method": "session/new", "params": object{"cwd": root, "hooks": object{"captureContent": tc.capture}}})
			id := read()["result"].(object)["sessionId"]
			read() // available commands
			write(object{"id": "prompt", "method": "session/prompt", "params": object{"sessionId": id, "prompt": []object{{"type": "text", "text": "inspect"}}}})
			var kinds, statuses []string
			var requestID, externalID any
			for {
				m := read()
				if m["id"] == "prompt" {
					break
				}
				switch m["method"] {
				case "session/request_permission":
					if m["id"] != externalID {
						t.Fatal("request does not match wait", m)
					}
					switch tc.option {
					case "cancel":
						write(object{"method": "session/cancel", "params": object{"sessionId": id}})
					case "cancelled_reply":
						write(object{"id": m["id"], "result": object{"outcome": object{"outcome": "cancelled", "optionId": "allow_once"}}})
					case "wrong_case":
						write(object{"id": m["id"], "result": object{"outcome": object{"outcome": "selected", "OptionID": "allow_once"}}})
					case "duplicate":
						write(object{"id": m["id"], "result": json.RawMessage(`{"outcome":{"outcome":"selected","optionId":"reject_once","optionId":"allow_once"}}`)})
					default:
						write(object{"id": m["id"], "result": object{"outcome": object{"outcome": "selected", "optionId": tc.option}}})
					}
				case "session/update":
					u := m["params"].(object)["update"].(object)
					if u["toolCallId"] == "read" {
						statuses = append(statuses, u["status"].(string))
					}
				case "libfx/hook":
					e := m["params"].(object)
					kind := e["type"].(string)
					if !strings.HasPrefix(kind, "wait.") && !strings.HasPrefix(kind, "permission.") && !strings.HasPrefix(kind, "tool.") {
						continue
					}
					kinds = append(kinds, kind)
					d := e["data"].(object)
					if call, ok := d["call"].(object); ok {
						if call["callId"] != "read" || call["name"] != "read_file" || tc.capture != (call["argumentsJson"] == args) {
							t.Fatal(e)
						}
					}
					switch kind {
					case "wait.start":
						requestID, externalID = d["requestId"], d["externalId"]
						if requestID == nil || d["callId"] != "read" || d["kind"] != "approval" || (d["prompt"] != nil) != tc.capture {
							t.Fatal(e)
						}
					case "wait.end":
						if requestID == nil || d["requestId"] != requestID || d["outcome"] != tc.outcome {
							t.Fatal(e)
						}
					case "permission.end":
						if tc.decision != "" && d["decision"] != tc.decision {
							t.Fatal(e)
						}
					case "tool.end", "tool.result":
						status := "failure"
						if tc.outcome == "accepted" {
							status = "success"
						}
						if d["status"] != status || (d["output"] != nil) != tc.capture {
							t.Fatal(e)
						}
						if tc.capture && status == "success" && !strings.Contains(d["output"].(string), "file contents") {
							t.Fatal(e)
						}
					}
				}
			}
			want := []string{"permission.start", "wait.start", "wait.end", "permission.end"}
			wantStatuses := []string{"pending", "failed"}
			if tc.outcome == "accepted" {
				want = append(want, "tool.start", "tool.end")
				wantStatuses = []string{"pending", "in_progress", "completed"}
			}
			want = append(want, "tool.result")
			if !slices.Equal(kinds, want) || !slices.Equal(statuses, wantStatuses) {
				t.Fatalf("got events %v and card statuses %v", kinds, statuses)
			}
		})
	}
}

func observerTestEditor(t *testing.T, root, storage, mode string, fixture agent.Provider) (func(object), func() object, func() []object) {
	t.Helper()
	in, send := io.Pipe()
	recv, out := io.Pipe()
	done := make(chan error, 1)
	go func() {
		defer out.Close()
		done <- Serve(context.Background(), in, out, Options{Storage: storage, Authenticate: func(context.Context) error { return nil }, Open: func(context.Context, string, string) (*agent.Agent, error) {
			w, err := workspace.Open(root, "")
			if err != nil {
				return nil, err
			}
			ss, err := session.Open(storage, root, false)
			if err != nil {
				return nil, err
			}
			return &agent.Agent{Session: ss, Provider: fixture, Workspace: w, Mode: mode, Profile: storage, HookSurface: "acp"}, nil
		}})
	}()
	t.Cleanup(func() { send.Close(); recv.Close(); <-done })
	enc, dec := json.NewEncoder(send), json.NewDecoder(recv)
	write := func(frame object) {
		t.Helper()
		frame["jsonrpc"] = "2.0"
		if err := enc.Encode(frame); err != nil {
			t.Fatal(err)
		}
	}
	read := func() object {
		t.Helper()
		var m object
		if err := dec.Decode(&m); err != nil {
			t.Fatal(err)
		}
		return m
	}
	endInput := func() []object {
		t.Helper()
		send.Close()
		var frames []object
		for {
			var m object
			err := dec.Decode(&m)
			if err == io.EOF {
				return frames
			}
			if err != nil {
				t.Fatal(err)
			}
			frames = append(frames, m)
		}
	}
	return write, read, endInput
}
