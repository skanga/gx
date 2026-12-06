package acp

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gx/internal/agent"
	"gx/internal/model"
	"gx/internal/session"
	"gx/internal/workspace"
)

type editorProvider struct {
	requests int
	waiting  chan struct{}
}

func (p *editorProvider) Turn(ctx context.Context, history []model.Message, _ []model.Tool, emit func(string)) (model.Message, error) {
	p.requests++
	switch p.requests {
	case 1:
		return model.Message{Role: "assistant", Calls: []model.Call{{ID: "read", Name: "read_file", Arguments: `{"path":"sample.txt"}`}}}, nil
	case 2:
		last := history[len(history)-1]
		if !strings.Contains(last.Content, "editor fixture") {
			return model.Message{}, io.ErrUnexpectedEOF
		}
		emit("done")
		return model.Message{Role: "assistant", Content: "done"}, nil
	default:
		close(p.waiting)
		<-ctx.Done()
		return model.Message{}, ctx.Err()
	}
}

func TestEditorSession(t *testing.T) {
	root, storage := t.TempDir(), t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "sample.txt"), []byte("editor fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	provider := &editorProvider{waiting: make(chan struct{})}
	var active *agent.Agent
	opts := Options{Storage: storage, Version: "test", Authenticate: func(context.Context) error { return nil }, Open: func(ctx context.Context, cwd, id string) (*agent.Agent, error) {
		w, err := workspace.Open(cwd, "")
		if err != nil {
			return nil, err
		}
		var s *session.Session
		if id == "" {
			s, err = session.Open(storage, cwd, false)
		} else {
			s, err = session.OpenWorkspaceID(storage, cwd, id)
		}
		if err != nil {
			return nil, err
		}
		active = &agent.Agent{Session: s, Workspace: w, Provider: provider, Mode: "ask"}
		return active, nil
	}}
	in, send := io.Pipe()
	recv, out := io.Pipe()
	ended := make(chan error, 1)
	go func() { ended <- Serve(context.Background(), in, out, opts); out.Close() }()
	t.Cleanup(func() {
		send.Close()
		recv.Close()
		select {
		case err := <-ended:
			if err != nil {
				t.Error(err)
			}
		case <-time.After(3 * time.Second):
			t.Error("server did not stop")
		}
	})
	enc := json.NewEncoder(send)
	dec := json.NewDecoder(recv)
	write := func(m object) {
		t.Helper()
		m["jsonrpc"] = "2.0"
		if err := enc.Encode(m); err != nil {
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
	call := func(method string, params object) object {
		t.Helper()
		write(object{"id": "client", "method": method, "params": params})
		return read()
	}
	if call("session/new", object{})["error"].(map[string]any)["code"] != float64(-32600) {
		t.Fatal("accepted uninitialized session")
	}
	if call("initialize", object{"protocolVersion": 2})["result"].(map[string]any)["protocolVersion"] != float64(1) {
		t.Fatal("version negotiation")
	}
	server := object{"name": "editor", "type": "http", "url": "https://example.org", "headers": []object{}}
	id := call("session/new", object{"cwd": root, "mcpServers": []object{server}})["result"].(map[string]any)["sessionId"]
	if len(active.MCP.EditorServers) != 1 || !active.MCP.WorkspaceOnly {
		t.Fatal("missing editor inventory")
	}
	if m := call("session/resume", object{"sessionId": id, "cwd": root, "mcpServers": nil}); m["error"] == nil || len(active.MCP.EditorServers) != 1 {
		t.Fatal("invalid inventory changed active session")
	}
	prompt := object{"sessionId": id, "prompt": []object{{"type": "text", "text": "inspect"}}}
	write(object{"id": "prompt", "method": "session/prompt", "params": prompt})
	var text string
	for {
		m := read()
		switch m["method"] {
		case "session/update":
			u := m["params"].(map[string]any)["update"].(map[string]any)
			if u["sessionUpdate"] == "agent_message_chunk" {
				text += u["content"].(map[string]any)["text"].(string)
			}
		case "session/request_permission":
			if m["params"].(map[string]any)["toolCall"].(map[string]any)["toolCallId"] != "read" {
				t.Fatal(m)
			}
			write(object{"id": m["id"], "result": object{"outcome": object{"outcome": "selected", "optionId": "allow"}}})
		default:
			if m["id"] != "prompt" || m["result"].(map[string]any)["stopReason"] != "end_turn" || text != "done" {
				t.Fatal(m, text)
			}
		}
		if m["id"] == "prompt" {
			break
		}
	}
	if call("session/close", object{"sessionId": id})["error"] != nil {
		t.Fatal("close")
	}
	for _, filter := range []object{{}, {"cwd": root}} {
		rows := call("session/list", filter)["result"].(map[string]any)["sessions"].([]any)
		if len(rows) != 1 || rows[0].(map[string]any)["sessionId"] != id || rows[0].(map[string]any)["title"] != "inspect" {
			t.Fatal(rows)
		}
	}
	for _, filter := range []object{{"cwd": ""}, {"cursor": ""}, {"cursor": "v1:-2:a"}} {
		if result := call("session/list", filter); result["error"].(map[string]any)["code"] != float64(-32602) {
			t.Fatal(result)
		}
	}
	write(object{"id": "load", "method": "session/load", "params": object{"sessionId": id, "cwd": root, "mcpServers": []object{server}, "_meta": object{"fx": object{"profileMcpServers": true}}}})
	for _, kind := range []string{"user_message_chunk", "tool_call", "tool_call_update", "agent_message_chunk"} {
		m := read()
		u := m["params"].(map[string]any)["update"].(map[string]any)
		if u["sessionUpdate"] != kind {
			t.Fatal(u)
		}
		switch kind {
		case "tool_call":
			if u["kind"] != "read" || u["rawInput"].(map[string]any)["path"] != "sample.txt" {
				t.Fatal(u)
			}
		case "tool_call_update":
			if content, _ := json.Marshal(u["content"]); !strings.Contains(string(content), "editor fixture") {
				t.Fatal(u)
			}
		case "agent_message_chunk":
			if u["content"].(map[string]any)["text"] != "done" {
				t.Fatal(u)
			}
		}
	}
	if m := read(); m["id"] != "load" || m["result"] == nil {
		t.Fatal(m)
	}
	if len(active.MCP.EditorServers) != 1 || active.MCP.WorkspaceOnly {
		t.Fatal("load lost requested inventory")
	}
	if call("session/resume", object{"sessionId": id, "cwd": root})["error"] != nil {
		t.Fatal("resume")
	}
	if len(active.MCP.EditorServers) != 0 || !active.MCP.WorkspaceOnly {
		t.Fatal("resume retained prior inventory")
	}
	write(object{"id": "cancelled", "method": "session/prompt", "params": prompt})
	select {
	case <-provider.waiting:
	case <-time.After(5 * time.Second):
		t.Fatal("provider did not start")
	}
	write(object{"method": "session/cancel", "params": object{"sessionId": id}})
	if m := read(); m["result"].(map[string]any)["stopReason"] != "cancelled" {
		t.Fatal(m)
	}
}
