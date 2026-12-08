package acp

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"gx/internal/agent"
	"gx/internal/provider"
	"gx/internal/session"
	"gx/internal/workspace"
)

func TestEditorObservesModelStream(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "go.mod"), []byte("module example"), 0600); err != nil {
		t.Fatal(err)
	}
	w, err := workspace.Open(root, "")
	if err != nil {
		t.Fatal(err)
	}
	ss, err := session.Open(t.TempDir(), root, false)
	if err != nil {
		t.Fatal(err)
	}
	defer ss.Close()
	c := &provider.Client{Protocol: "chat", BaseURL: "http://fixture", APIKey: "fixture", Model: "fixture"}
	var wire bytes.Buffer
	s := server{initialized: true, out: json.NewEncoder(&wire), active: &active{a: &agent.Agent{Session: ss, Workspace: w, Provider: c, Mode: "full-access"}}}
	s.active.hooks.Store(&observerHooks{})
	const reasoning = `{"choices":[{"delta":{"reasoning_content":"checking"}}]}`
	const tool = `{"choices":[{"delta":{"tool_calls":[{"index":0,"id":"read","type":"function","function":{"name":"read_file","arguments":"{\"path\":\"go.mod\"}"}}]},"finish_reason":"tool_calls"}]}`
	const first = `{"choices":[{"delta":{"content":"module "}}]}`
	const last = `{"choices":[{"delta":{"content":"example"},"finish_reason":"stop"}]}`
	requests := 0
	c.HTTP = &http.Client{Transport: compactTransport(func(r *http.Request) (*http.Response, error) {
		requests++
		if count := strings.Count(wire.String(), `"type":"model.admitted"`); count != requests {
			t.Errorf("transport received request %d after %d admission events", requests, count)
		}
		items := []string{reasoning, tool, "[DONE]"}
		if requests > 1 {
			items = []string{first, last, "[DONE]"}
		}
		stream := "data: " + strings.Join(items, "\n\ndata: ") + "\n\n"
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": []string{"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(stream))}, nil
	})}
	result, issue := editorTestPrompt(t, &s, &wire, "read go.mod")
	if issue != nil || result.StopReason != "end_turn" || requests != 2 {
		t.Fatal(result, issue, requests)
	}
	var phases []string
	for _, line := range bytes.Split(bytes.TrimSpace(wire.Bytes()), []byte("\n")) {
		var frame struct {
			Method string
			Params struct {
				Type      string
				StepIndex uint64
				Data      struct {
					ModelCallID  uint64
					FinishReason string
				}
			}
		}
		if err := json.Unmarshal(line, &frame); err != nil {
			t.Fatal(err)
		}
		e := frame.Params
		if frame.Method != "libfx/hook" || !strings.HasPrefix(e.Type, "model.") {
			continue
		}
		if id := uint64(1 + len(phases)/4); e.Data.ModelCallID != id || e.StepIndex != id {
			t.Fatalf("wrong call or step for %s: %+v", e.Type, e)
		}
		phases = append(phases, e.Type)
		if e.Type == "model.end" && e.Data.ModelCallID == 1 && e.Data.FinishReason != "tool-calls" {
			t.Fatal(e)
		}
	}
	want := []string{"model.start", "model.admitted", "model.output_start", "model.end"}
	if !slices.Equal(phases, append(slices.Clone(want), want...)) {
		t.Fatal(phases)
	}
}

func TestEditorCancelsOnFirstModelOutput(t *testing.T) {
	root := t.TempDir()
	c := &provider.Client{Protocol: "chat", BaseURL: "http://fixture", APIKey: "fixture", Model: "fixture"}
	c.HTTP = &http.Client{Transport: compactTransport(func(r *http.Request) (*http.Response, error) {
		if r.Method == http.MethodGet {
			return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(`{"data":[]}`))}, nil
		}
		reader, writer := io.Pipe()
		go func() {
			// Reasoning alone is enough to let the editor interrupt the model.
			_, err := io.WriteString(writer, "data: "+`{"choices":[{"delta":{"reasoning_content":"working"}}]}`+"\n\n")
			if err == nil {
				<-r.Context().Done()
			}
			writer.CloseWithError(r.Context().Err())
		}()
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": []string{"text/event-stream"}}, Body: reader}, nil
	})}
	write, read, _ := observerTestEditor(t, root, t.TempDir(), "full-access", c)
	write(object{"id": "init", "method": "initialize", "params": object{"protocolVersion": 1}})
	if reply := read(); reply["error"] != nil {
		t.Fatal(reply)
	}
	write(object{"id": "new", "method": "session/new", "params": object{"hooks": object{}, "cwd": root}})
	id := read()["result"].(object)["sessionId"]
	read()
	write(object{"id": "prompt", "method": "session/prompt", "params": object{"sessionId": id, "prompt": []object{{"type": "text", "text": "inspect"}}}})
	var phases []string
	for {
		m := read()
		if m["id"] == "prompt" {
			if m["result"].(object)["stopReason"] != "cancelled" {
				t.Fatal(m)
			}
			break
		}
		if m["method"] != "libfx/hook" {
			continue
		}
		e := m["params"].(object)
		kind := e["type"].(string)
		if !strings.HasPrefix(kind, "model.") {
			continue
		}
		phases = append(phases, kind)
		if kind == "model.output_start" {
			write(object{"method": "session/cancel", "params": object{"sessionId": id}})
		}
		if kind == "model.end" && e["data"].(object)["cancelled"] != true {
			t.Fatal(e)
		}
	}
	if !slices.Equal(phases, []string{"model.start", "model.admitted", "model.output_start", "model.end"}) {
		t.Fatal(phases)
	}
}
