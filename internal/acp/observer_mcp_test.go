package acp

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"gx/internal/mcp"
	"gx/internal/model"
)

// Shared editor servers start the current executable with an inherited
// listener. Dispatch that invocation the same way as the gx CLI.
func TestMain(m *testing.M) {
	if len(os.Args) == 3 && os.Args[1] == "--gx-internal-mcp-owner" {
		if err := mcp.ServeOwner(os.Args[2]); err != nil {
			os.Exit(1)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func TestEditorObservesMCPInput(t *testing.T) {
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip(err)
	}
	script, err := filepath.Abs("../../tests/integration/mcp_stdio.py")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		mode, kind, action, outcome string
		capture                     bool
	}{
		{"confirm-yes", "mcp_form", "accept", "accepted", true},
		{"confirm-url-accept", "mcp_url", "accept", "accepted", true},
		{"confirm-decline", "mcp_form", "decline", "denied", false},
		{"confirm-cancel", "mcp_form", "cancel", "cancelled", true},
		{"confirm-yes", "mcp_form", "invalid", "failed", true},
		{"direct-form", "mcp_form", "accept", "accepted", false},
		{"direct-url", "mcp_url", "accept", "accepted", true},
		{"confirm-yes", "mcp_form", "interrupt", "cancelled", false},
		{"confirm-yes", "mcp_form", "eof", "", false},
	} {
		t.Run(tc.mode+"-"+tc.action, func(t *testing.T) {
			root, storage := t.TempDir(), t.TempDir()
			fixture := reconnectModel(func(h []model.Message, _ []model.Tool) model.Message {
				if h[len(h)-1].Role == "user" {
					return model.Message{Role: "assistant", Calls: []model.Call{{ID: "call_form", Name: "mcp_fixture_echo", Arguments: `{"text":"hello","count":3,"items":["x",2]}`}}}
				}
				return model.Message{Role: "assistant", Content: "done"}
			})
			write, read, endInput := observerTestEditor(t, root, storage, "full-access", fixture)
			wire := filepath.Join(storage, "wire")
			env := []object{}
			for k, v := range map[string]string{"EXPECTED_DIR": root, "WIRE": wire, "MODE": tc.mode, "DESTINATION": "https://example.test/authorize", "LEGACY_VERSION": "2025-11-25", "DIRECT_ACTION": "accept"} {
				env = append(env, object{"name": k, "value": v})
			}
			write(object{"id": "init", "method": "initialize", "params": object{"protocolVersion": 1, "clientCapabilities": object{"elicitation": object{"form": object{}, "url": object{}}}}})
			if m := read(); m["error"] != nil {
				t.Fatal(m)
			}
			write(object{"id": "new", "method": "session/new", "params": object{"cwd": root, "hooks": object{"captureContent": tc.capture}, "mcpServers": []object{{"name": "fixture", "command": python, "args": []string{script}, "env": env}}}})
			id := read()["result"].(object)["sessionId"]
			read()
			write(object{"id": "p", "method": "session/prompt", "params": object{"sessionId": id, "prompt": []object{{"type": "text", "text": "use echo"}}}})
			var kinds []string
			var operation, wait, external any
			for {
				m := read()
				if m["id"] == "p" {
					if m["error"] != nil {
						t.Fatal(m)
					}
					break
				}
				switch m["method"] {
				case "elicitation/create":
					if m["id"] != external || m["params"].(object)["toolCallId"] != "call_form" {
						t.Fatal(m)
					}
					if tc.action == "eof" {
						for _, frame := range endInput() {
							if frame["method"] == "libfx/hook" {
								t.Fatalf("unexpected hook after EOF: %v", frame)
							}
						}
						if !slices.Equal(kinds, []string{"mcp.start", "mcp.request", "wait.start"}) {
							t.Fatal(kinds)
						}
						return
					}
					if tc.action == "interrupt" {
						write(object{"method": "session/cancel", "params": object{"sessionId": id}})
						continue
					}
					answer := object{"action": tc.action}
					if tc.action == "invalid" {
						answer = object{"action": "accept", "content": object{"confirmed": "wrong type"}}
					}
					if tc.action == "accept" && tc.kind == "mcp_form" {
						answer["content"] = object{"confirmed": true}
					}
					if tc.mode == "direct-form" {
						answer["content"] = object{"choice": "legacy-private"}
					}
					write(object{"id": m["id"], "result": answer})
				case "libfx/hook":
					e := m["params"].(object)
					kind := e["type"].(string)
					if !strings.HasPrefix(kind, "mcp.") && !strings.HasPrefix(kind, "wait.") {
						continue
					}
					kinds = append(kinds, kind)
					d := e["data"].(object)
					if e["sessionId"] != id || e["stepIndex"] != float64(1) {
						t.Fatal(e)
					}
					switch kind {
					case "mcp.start":
						operation = d["operationId"]
						if operation == nil || d["callId"] != "call_form" || d["server"] != "fixture" || d["tool"] != "echo" || d["transport"] != "stdio" {
							t.Fatal(e)
						}
					case "mcp.request":
						if d["operationId"] != operation || d["requestIdKind"] != "engine" || d["requestId"] == nil {
							t.Fatal(e)
						}
					case "wait.start":
						wait, external = d["requestId"], d["externalId"]
						if wait == nil || wait == operation || d["kind"] != tc.kind || d["callId"] != "call_form" || d["server"] != "fixture" || (d["prompt"] != nil) != tc.capture || (d["schemaJson"] != nil) != (tc.capture && tc.kind == "mcp_form") {
							t.Fatal(e)
						}
					case "wait.end":
						if wait != d["requestId"] || d["outcome"] != tc.outcome || (d["answers"] != nil) != tc.capture {
							t.Fatal(e)
						}
						if tc.capture {
							answers := d["answers"].([]any)
							if tc.kind == "mcp_url" || tc.action == "invalid" {
								if len(answers) != 0 {
									t.Fatal(e)
								}
							} else {
								if len(answers) != 1 {
									t.Fatal(e)
								}
								var body object
								if json.Unmarshal([]byte(answers[0].(string)), &body) != nil || body["action"] != tc.action {
									t.Fatal(e)
								}
							}
						}
					case "mcp.end":
						status := "success"
						if tc.action == "invalid" {
							status = "failure"
						} else if tc.action == "cancel" || tc.action == "interrupt" {
							status = "cancelled"
						}
						if d["operationId"] != operation || d["status"] != status {
							t.Fatal(e)
						}
					}
				}
			}
			if !slices.Equal(kinds, []string{"mcp.start", "mcp.request", "wait.start", "wait.end", "mcp.end"}) {
				log, _ := os.ReadFile(wire)
				t.Fatalf("events %v, fixture wire %s", kinds, log)
			}
		})
	}
}
