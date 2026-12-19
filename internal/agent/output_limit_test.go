package agent

import (
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gx/internal/model"
	"gx/internal/provider"
)

func TestOutputLimitAfterHostedToolStopsImmediately(t *testing.T) {
	a, _ := newTestAgent(t, "ask")
	attempts := 0
	a.Provider = turnFunc(func(context.Context, []model.Message, []model.Tool, func(string)) (model.Message, error) {
		attempts++
		return model.Message{Role: "assistant", Calls: []model.Call{toolCall("pending", "read_file", map[string]string{"path": "sample"})}, OutputCut: &model.OutputCut{ProviderExecuted: true}}, model.ErrOutputLimit
	})
	if err := a.Run(context.Background(), "look up the package"); !errors.Is(err, model.ErrOutputLimit) || attempts != 1 {
		t.Fatal(attempts, err)
	}
	messages := a.Session.Messages()
	last := messages[len(messages)-1]
	if len(last.Calls) != 0 || last.OutputCut != nil || last.TurnSummary == nil || !last.TurnSummary.Failed || last.Content == "" {
		t.Fatal(last)
	}
}

func TestCutResponseWritesOnlyConfirmedFiles(t *testing.T) {
	for _, protocol := range []string{"chat", "codex"} {
		t.Run(protocol, func(t *testing.T) {
			a, _ := newTestAgent(t, "full-access")
			a.SessionTitles = new(bool)
			turns := 0
			transport := searchGatewayTransport(func(req *http.Request) (*http.Response, error) {
				if req.Method == http.MethodGet {
					return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"data":[{"id":"fixture"}]}`))}, nil
				}
				turns++
				var frames []string
				if turns == 1 {
					if protocol == "chat" {
						frames = []string{`{"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"a","function":{"name":"write_file","arguments":"{\"path\":\"first.txt\",\"content\":\"one\"}"}},{"index":1,"id":"b","function":{"name":"write_file","arguments":"{\"path\":\"last.txt\",\"content\":\"two\"}"}}]},"finish_reason":"length"}]}`, "[DONE]"}
					} else {
						frames = []string{
							`{"type":"response.output_item.added","output_index":0,"item":{"type":"function_call","call_id":"a","name":"write_file"}}`,
							`{"type":"response.function_call_arguments.done","output_index":0,"arguments":"{\"path\":\"first.txt\",\"content\":\"one\"}"}`,
							`{"type":"response.output_item.added","output_index":1,"item":{"type":"function_call","call_id":"b","name":"write_file"}}`,
							`{"type":"response.function_call_arguments.done","output_index":1,"arguments":"{\"path\":\"last.txt\",\"content\":\"two\"}"}`,
							`{"type":"response.incomplete","response":{"incomplete_details":{"reason":"max_output_tokens"}}}`,
						}
					}
				} else {
					body, err := io.ReadAll(req.Body)
					if err != nil {
						return nil, err
					}
					if strings.Contains(string(body), "last.txt") || strings.Contains(string(body), "first.txt") != (protocol == "codex") {
						t.Error("unconfirmed calls leaked into recovery or confirmed call was lost")
					}
					if protocol == "chat" {
						frames = []string{`{"choices":[{"index":0,"delta":{"content":"Done."},"finish_reason":"stop"}]}`, "[DONE]"}
					} else {
						frames = []string{`{"type":"response.output_text.delta","output_index":0,"delta":"Done."}`, `{"type":"response.completed","response":{"status":"completed"}}`}
					}
				}
				wire := "data: " + strings.Join(frames, "\n\ndata: ") + "\n\n"
				return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(wire))}, nil
			})
			a.Provider = &provider.Client{Protocol: protocol, Model: "fixture", BaseURL: "http://localhost:8765", APIKey: "fixture", HTTP: &http.Client{Transport: transport}}
			if err := a.Run(context.Background(), "Write the files."); err != nil {
				t.Fatal(err)
			}
			if turns != 2 {
				t.Fatal(turns)
			}
			for _, file := range []string{"first.txt", "last.txt"} {
				data, err := os.ReadFile(filepath.Join(a.Workspace.Root, file))
				if protocol == "codex" && file == "first.txt" {
					if err != nil || string(data) != "one" {
						t.Fatal(string(data), err)
					}
				} else if !os.IsNotExist(err) {
					t.Fatalf("unexpected file %s: %q %v", file, data, err)
				}
			}
		})
	}
}
