package acp

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gx/internal/agent"
	"gx/internal/profile"
	"gx/internal/provider"
	"gx/internal/session"
	"gx/internal/workspace"
)

func TestEditorObservesPermissionReviewAttempts(t *testing.T) {
	for _, scenario := range []string{"record", "observe", "record directory unavailable"} {
		t.Run(scenario, func(t *testing.T) {
			capture := scenario == "observe"
			store := t.TempDir()
			t.Setenv("GX_DEBUG_REVIEW_RECORD", map[bool]string{false: "1", true: "0"}[capture])
			dir := filepath.Join(store, "review-records")
			tracePath := filepath.Join(store, "trace.log")
			if scenario == "record directory unavailable" {
				t.Setenv("GX_TRACE_LOG", tracePath)
				t.Setenv("GX_TRACE_SCOPES", "review_record")
				if err := os.WriteFile(dir, []byte("occupied"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			var bodies []string
			root := t.TempDir()
			target := filepath.Join(t.TempDir(), "reviewed.txt")
			if err := os.WriteFile(target, []byte("original"), 0600); err != nil {
				t.Fatal(err)
			}
			ss, err := session.Open(t.TempDir(), root, false)
			if err != nil {
				t.Fatal(err)
			}
			defer ss.Close()
			ws, err := workspace.Open(root, "")
			if err != nil {
				t.Fatal(err)
			}
			client := &provider.Client{Model: "coder", Connection: &profile.ModProvider{Name: "fixture", Protocol: "openai-chat-completions", BaseURL: "http://fixture/v1", ToolChoice: "send", Reviewer: "reviewer"}}
			reviews, turns := 0, 0
			client.HTTP = &http.Client{Transport: compactTransport(func(r *http.Request) (*http.Response, error) {
				var body struct{ Model string }
				raw, err := io.ReadAll(r.Body)
				if err != nil {
					return nil, err
				}
				if err := json.Unmarshal(raw, &body); err != nil {
					return nil, err
				}
				var name, id string
				var args object
				delta := object{}
				finish := "stop"
				switch body.Model {
				case "reviewer":
					bodies = append(bodies, string(raw))
					reviews++
					switch reviews {
					case 1:
						return &http.Response{StatusCode: 503, Body: io.NopCloser(strings.NewReader("")), Header: http.Header{}}, nil
					case 2:
						delta["content"] = "malformed"
					case 3:
						name, id, args = "permission_decision", "caution", object{"decision": "caution", "category": "system_harm", "evidence": "reviewed.txt"}
					case 4:
						name, id, args = "permission_decision", "confirmed", object{"decision": "clear"}
					default:
						t.Fatal("unexpected review", reviews)
					}
				case "coder":
					turns++
					if turns == 1 {
						name, id, args = "write_file", "write-pending", object{"path": target, "content": "approved"}
					} else {
						delta["content"] = "done"
					}
				default:
					t.Fatalf("unexpected model %q", body.Model)
				}
				if name != "" {
					raw, _ := json.Marshal(args)
					delta["tool_calls"] = []object{{"index": 0, "id": id, "function": object{"name": name, "arguments": string(raw)}}}
					finish = "tool_calls"
				}
				event, _ := json.Marshal(object{"choices": []object{{"delta": delta, "finish_reason": finish}}, "usage": object{"prompt_tokens": 7, "completion_tokens": 3}})
				return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: io.NopCloser(strings.NewReader("data: " + string(event) + "\n\ndata: [DONE]\n\n"))}, nil
			})}
			var wire bytes.Buffer
			s := server{initialized: true, out: json.NewEncoder(&wire), active: &active{a: &agent.Agent{Profile: store, Session: ss, Workspace: ws, Provider: client, Mode: "auto"}}}
			s.active.hooks.Store(&observerHooks{capture: capture})
			result, issue := editorTestPrompt(t, &s, &wire, "write the file")
			data, err := os.ReadFile(target)
			if issue != nil || result.StopReason != "end_turn" || reviews != 4 || turns != 2 || err != nil || string(data) != "approved" {
				t.Fatal(result, issue, reviews, turns, string(data), err)
			}
			if scenario == "record directory unavailable" {
				log, err := os.ReadFile(tracePath)
				if err != nil {
					t.Fatal(err)
				}
				lines := strings.Split(strings.TrimSpace(string(log)), "\n")
				if len(lines) != reviews {
					t.Fatal(lines)
				}
				for i, line := range lines {
					want := fmt.Sprintf(`[review_record] review record dropped call="write-pending" attempt=%d step=open folder err=expected a private directory`, []int{1, 2, 3, 1}[i])
					if !strings.HasSuffix(line, want) {
						t.Fatal(line)
					}
				}
			} else if !capture {
				files, err := os.ReadDir(dir)
				if err != nil || len(files) != 1 {
					t.Fatal(files, err)
				}
				data, err := os.ReadFile(filepath.Join(dir, files[0].Name()))
				if err != nil {
					t.Fatal(err)
				}
				lines := bytes.Split(bytes.TrimSpace(data), []byte("\n"))
				if len(lines) != len(bodies) {
					t.Fatal(len(lines))
				}
				for i, line := range lines {
					var row struct {
						V, Attempt                             int
						At                                     int64  `json:"at_ms"`
						Call                                   string `json:"target_call_id"`
						Model, Result, Answer, Payload, Review string
					}
					wantResult := []string{"transient_failure", "malformed", "answered", "answered"}[i]
					wantAnswer := []string{"", "malformed", `{"category":"system_harm","decision":"caution","evidence":"reviewed.txt"}`, `{"decision":"clear"}`}[i]
					if err := json.Unmarshal(line, &row); err != nil || row.V != 1 || row.At <= 0 || row.Call != "write-pending" || row.Model != "reviewer" || row.Attempt != []int{1, 2, 3, 1}[i] || row.Review != []string{"first", "first", "first", "confirm"}[i] || row.Result != wantResult || row.Answer != wantAnswer || row.Payload != bodies[i] {
						t.Fatalf("review record %d mismatch: result=%q answer=%q err=%v", i, row.Result, row.Answer, err)
					}
				}
			} else if _, err := os.Stat(dir); !os.IsNotExist(err) {
				t.Fatal("recording disabled", err)
			}
			starts, ends := 0, 0
			for _, line := range bytes.Split(bytes.TrimSpace(wire.Bytes()), []byte("\n")) {
				var frame struct {
					Method string
					Params struct {
						Type      string
						StepIndex int
						Data      struct {
							ModelCallID                                                   int
							Purpose, Model, ToolChoice, ParentCallID, FinishReason, Error string
							MessageCount                                                  int
							Messages                                                      []struct {
								Role      string
								ToolCalls []struct{ CallID, ArgumentsJSON string }
							}
							Tools  []struct{ Name, InputSchemaJSON string }
							Output *string
							Usage  struct{ InputTokens int }
						}
					}
				}
				if err := json.Unmarshal(line, &frame); err != nil {
					t.Fatal(err)
				}
				e := frame.Params
				d := e.Data
				if frame.Method != "libfx/hook" || d.ModelCallID < 2 || d.ModelCallID > 5 {
					continue
				}
				switch e.Type {
				case "model.start":
					if starts != ends || d.ModelCallID != 2+starts || e.StepIndex != 1 || d.Model != "reviewer" || d.ParentCallID != "write-pending" || d.Purpose != "permission_review" || d.ToolChoice != "required" || d.MessageCount != 2 || len(d.Tools) != 1 || d.Tools[0].Name != "permission_decision" {
						t.Fatal(string(line))
					}
					if capture {
						if len(d.Messages) != 2 || d.Messages[1].Role != "assistant" || len(d.Messages[1].ToolCalls) != 1 || d.Messages[1].ToolCalls[0].CallID != "write-pending" || !strings.Contains(d.Messages[1].ToolCalls[0].ArgumentsJSON, "reviewed.txt") || d.Tools[0].InputSchemaJSON == "" {
							t.Fatal(string(line))
						}
					} else if len(d.Messages) != 0 || d.Tools[0].InputSchemaJSON != "" || bytes.Contains(line, []byte(target)) {
						t.Fatal("unexpected capture", string(line))
					}
					starts++
				case "model.end":
					if starts != ends+1 || d.ModelCallID != 2+ends || (d.Error != "") != (ends == 0) || ends > 0 && d.Usage.InputTokens != 7 || ends >= 2 && d.FinishReason != "tool-calls" || !capture && d.Output != nil {
						t.Fatal(string(line))
					}
					ends++
				default:
					t.Fatal(string(line))
				}
			}
			if starts != 4 || ends != 4 {
				t.Fatal(starts, ends)
			}
		})
	}
}

func TestEditorCancelsPendingPermissionReview(t *testing.T) {
	root := t.TempDir()
	target := filepath.Join(t.TempDir(), "pending.txt")
	if err := os.WriteFile(target, []byte("original"), 0600); err != nil {
		t.Fatal(err)
	}
	client := &provider.Client{Model: "coder", Connection: &profile.ModProvider{Name: "fixture", Protocol: "openai-chat-completions", BaseURL: "http://fixture/v1", Reviewer: "reviewer"}}
	client.HTTP = &http.Client{Transport: compactTransport(func(r *http.Request) (*http.Response, error) {
		if r.Method == http.MethodGet {
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"data":[]}`)), Header: http.Header{}}, nil
		}
		var body struct{ Model string }
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			return nil, err
		}
		if body.Model == "reviewer" {
			<-r.Context().Done()
			return nil, r.Context().Err()
		}
		args, _ := json.Marshal(object{"path": target, "content": "changed"})
		call := object{"index": 0, "id": "pending", "function": object{"name": "write_file", "arguments": string(args)}}
		event, _ := json.Marshal(object{"choices": []object{{"delta": object{"tool_calls": []object{call}}, "finish_reason": "tool_calls"}}})
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: io.NopCloser(strings.NewReader("data: " + string(event) + "\n\ndata: [DONE]\n\n"))}, nil
	})}
	write, read, _ := observerTestEditor(t, root, t.TempDir(), "auto", client)
	write(object{"id": "init", "method": "initialize", "params": object{"protocolVersion": 1}})
	read()
	write(object{"id": "new", "method": "session/new", "params": object{"hooks": object{}, "cwd": root}})
	id := read()["result"].(object)["sessionId"]
	read()
	write(object{"id": "prompt", "method": "session/prompt", "params": object{"sessionId": id, "prompt": []object{{"type": "text", "text": "edit the file"}}}})
	var callID any
	ended := false
	for {
		frame := read()
		if frame["id"] == "prompt" {
			if frame["result"].(object)["stopReason"] != "cancelled" || !ended {
				t.Fatal(frame, ended)
			}
			break
		}
		if frame["method"] != "libfx/hook" {
			continue
		}
		e := frame["params"].(object)
		d := e["data"].(object)
		if e["type"] == "model.start" && d["purpose"] == "permission_review" {
			if callID != nil || d["parentCallId"] != "pending" {
				t.Fatal(e)
			}
			callID = d["modelCallId"]
			write(object{"method": "session/cancel", "params": object{"sessionId": id}})
		}
		if e["type"] == "model.end" && callID != nil && d["modelCallId"] == callID {
			if ended || d["cancelled"] != true {
				t.Fatal(e)
			}
			ended = true
		}
	}
	if data, err := os.ReadFile(target); err != nil || string(data) != "original" {
		t.Fatal(string(data), err)
	}
}
