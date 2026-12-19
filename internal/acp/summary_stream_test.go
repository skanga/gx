package acp

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"gx/internal/agent"
	"gx/internal/provider"
	"gx/internal/session"
	"gx/internal/workspace"
)

func TestEditorResponsesSummaryStream(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	root := t.TempDir()
	saved, err := session.Open(t.TempDir(), root, false)
	if err != nil {
		t.Fatal(err)
	}
	defer saved.Close()
	w, err := workspace.Open(root, "")
	if err != nil {
		t.Fatal(err)
	}
	events := []string{
		`{"type":"response.reasoning_text.delta","output_index":0,"delta":"private fixture"}`,
		`{"type":"response.reasoning_summary_text.delta","output_index":0,"delta":"Checking "}`,
		`{"type":"response.reasoning_summary_text.delta","output_index":0,"delta":"tests"}`,
		`{"type":"response.reasoning_summary_part.done","output_index":0}`,
		`{"type":"response.output_text.delta","output_index":1,"delta":"Passed"}`,
		`{"type":"response.completed","response":{"status":"completed"}}`,
	}
	client := &provider.Client{Protocol: "codex", APIKey: "fixture", Model: "gpt-5.6-luna", HTTP: &http.Client{Transport: compactTransport(func(r *http.Request) (*http.Response, error) {
		if !strings.HasSuffix(r.URL.Path, "/responses") {
			return &http.Response{StatusCode: 404, Body: http.NoBody}, nil
		}
		body := "data: " + strings.Join(events, "\n\ndata: ") + "\n\n"
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(body))}, nil
	})}}
	var wire bytes.Buffer
	s := server{initialized: true, out: json.NewEncoder(&wire), active: &active{a: &agent.Agent{Provider: client, Session: saved, Workspace: w, Mode: "ask"}}}
	result, issue := editorTestPrompt(t, &s, &wire, "Run tests")
	if issue != nil || result.StopReason != "end_turn" {
		t.Fatal(issue, wire.String())
	}
	var got []string
	for _, line := range bytes.Split(bytes.TrimSpace(wire.Bytes()), []byte("\n")) {
		var event struct {
			Params struct {
				Update struct {
					SessionUpdate, MessageID string
					Content                  struct{ Text string }
				}
			}
		}
		if err := json.Unmarshal(line, &event); err != nil {
			t.Fatal(err)
		}
		u := event.Params.Update
		if u.SessionUpdate == "agent_thought_chunk" && u.MessageID != "" {
			t.Fatal("summary joined assistant message")
		}
		if u.Content.Text != "" {
			got = append(got, u.SessionUpdate+"="+u.Content.Text)
		}
	}
	if strings.Join(got, "|") != "agent_thought_chunk=Checking |agent_thought_chunk=tests|agent_thought_chunk=\n\n|agent_message_chunk=Passed" {
		t.Fatalf("stream %q", got)
	}
	messages := saved.Messages()
	if messages[len(messages)-1].Content != "Passed" {
		t.Fatal("summary changed saved answer")
	}
}
