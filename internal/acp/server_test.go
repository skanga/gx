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
	"gx/internal/testutil"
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
		p.waiting <- struct{}{}
		<-ctx.Done()
		return model.Message{}, ctx.Err()
	}
}

func TestEditorSession(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("USERPROFILE", os.Getenv("HOME"))
	root, storage := testutil.Workspace(t), t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "sample.txt"), []byte("editor fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	provider := &editorProvider{waiting: make(chan struct{}, 1)}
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
		for {
			m := read()
			if m["method"] != "session/update" {
				return m
			}
			u := m["params"].(object)["update"].(object)
			if u["sessionUpdate"] != "session_info_update" && u["sessionUpdate"] != "available_commands_update" {
				t.Fatal(m)
			}
		}
	}
	if call("session/new", object{})["error"].(map[string]any)["code"] != float64(-32600) {
		t.Fatal("accepted uninitialized session")
	}
	if call("initialize", object{"protocolVersion": 2})["result"].(map[string]any)["protocolVersion"] != float64(1) {
		t.Fatal("version negotiation")
	}
	if r := call("session/prompt", object{"sessionId": "missing"}); r["error"].(object)["message"] != "No active session" {
		t.Fatal(r)
	}
	server := object{"name": "editor", "type": "http", "url": "https://example.org", "headers": []object{}}
	id := call("session/new", object{"cwd": root, "mcpServers": []object{server}})["result"].(map[string]any)["sessionId"]
	if u := read()["params"].(object)["update"].(object); u["sessionUpdate"] != "available_commands_update" {
		t.Fatal(u)
	}
	if len(active.MCP.EditorServers) != 1 || !active.MCP.WorkspaceOnly {
		t.Fatal("missing editor inventory")
	}
	if m := call("session/resume", object{"sessionId": id, "cwd": root, "mcpServers": nil}); m["error"] == nil || len(active.MCP.EditorServers) != 1 {
		t.Fatal("invalid inventory changed active session")
	}
	// fx parses every server before it checks the inventory for duplicate names.
	command := filepath.Join(root, "editor-server")
	for _, tc := range []struct {
		entry object
		want  string
	}{
		{object{}, "Each MCP server requires name"},
		{object{"name": nil}, "MCP server name must be a non-empty string"},
		{object{"name": "editor"}, "Each stdio MCP server requires command"},
		{object{"name": "editor", "command": 1}, "MCP server command must be a non-empty string"},
		{object{"name": "editor", "command": "relative"}, "MCP server command must be an absolute executable path"},
		{object{"name": "editor", "command": command}, "Each stdio MCP server requires args"},
		{object{"name": "editor", "command": command, "args": nil}, "Each stdio MCP server requires env"},
		{object{"name": "editor", "command": command, "args": nil, "env": []object{}}, "MCP server args must be an array of strings"},
		{object{"name": "editor", "command": command, "args": []string{}, "env": []object{{"Name": "TOKEN", "value": "value"}}}, "MCP server env must be an array of name/value string entries"},
		{object{"name": "editor", "type": "http"}, "Each HTTP MCP server requires url"},
		{object{"name": "editor", "type": "sse", "url": "https://example.org"}, "Each HTTP MCP server requires headers"},
		{object{"name": "editor", "type": "http", "url": "https://example.org", "headers": []object{{"name": "X-Test", "Value": "value"}}}, "MCP server headers must be valid unique name/value string entries"},
		{object{"name": "editor", "type": "acp"}, "Each ACP MCP server requires serverId"},
		{object{"name": "editor", "type": "acp", "serverId": nil}, "MCP server serverId must be a non-empty string of at most 256 bytes"},
		{server, "MCP server names must be unique: editor appears more than once"},
	} {
		params := object{"sessionId": id, "cwd": root, "mcpServers": []object{server, tc.entry}}
		reply := call("session/load", params)
		issue, ok := reply["error"].(object)
		if !ok || issue["code"] != float64(-32602) || issue["message"] != tc.want {
			t.Fatalf("load with %v: got %v, want %q", tc.entry, reply, tc.want)
		}
		if len(active.MCP.EditorServers) != 1 || active.MCP.EditorServers[0].Name != "editor" {
			t.Fatal("invalid load replaced the active editor inventory")
		}
	}
	for _, tc := range []struct {
		cwd     any
		message string
	}{
		{"", "cwd must be an absolute path"},
		{42, "cwd must be a string"},
		{filepath.Join(root, "missing"), "cwd must name an existing directory"},
		{filepath.Join(root, "sample.txt"), "cwd must name an existing directory"},
	} {
		got := call("session/new", object{"cwd": tc.cwd})
		issue, _ := got["error"].(object)
		if issue["message"] != tc.message || issue["code"] != float64(-32602) {
			t.Fatalf("cwd %v: %v", tc.cwd, got)
		}
	}
	if reply := call("session/resume", object{"sessionId": id, "cwd": nil, "mcpServers": []object{server}}); reply["error"] != nil {
		t.Fatal(reply)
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
			write(object{"id": m["id"], "result": object{"outcome": object{"outcome": "selected", "optionId": "allow_once"}}})
		default:
			if m["error"] != nil || m["id"] != "prompt" || m["result"].(map[string]any)["stopReason"] != "end_turn" || text != "done" {
				t.Fatal(m, text)
			}
		}
		if m["id"] == "prompt" {
			break
		}
	}
	for _, params := range []object{nil, {"sessionId": 123}, {"sessionID": id}} {
		got := call("session/close", params)
		issue, _ := got["error"].(object)
		if issue["code"] != float64(-32602) || issue["message"] != "Missing sessionId" {
			t.Fatal(got)
		}
	}
	if call("session/close", object{"sessionId": id, "prompt": "ignored"})["error"] != nil {
		t.Fatal("close")
	}
	if issue := call("session/close", object{"sessionId": id})["error"].(object); issue["message"] != "Session is not active" {
		t.Fatal(issue)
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
	write(object{"id": "load", "method": "session/load", "params": object{"sessionId": id, "mcpServers": []object{server}, "_meta": object{"fx": object{"profileMcpServers": true}}}})
	for _, kind := range []string{"user_message_chunk", "tool_call", "tool_call_update", "agent_message_chunk", "session_info_update", "available_commands_update"} {
		m := read()
		u := m["params"].(map[string]any)["update"].(map[string]any)
		if u["sessionUpdate"] != kind {
			t.Fatal(u)
		}
		switch kind {
		case "available_commands_update":
			commands := u["availableCommands"].([]any)
			if len(commands) != 1 || commands[0].(object)["name"] != "compact" {
				t.Fatal(u)
			}
		case "session_info_update":
			stamp, _ := u["updatedAt"].(string)
			if _, err := time.Parse(time.RFC3339Nano, stamp); err != nil || u["title"] != "inspect" {
				t.Fatal(u)
			}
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
	// The provider is still working when the editor changes permissions.
	for _, method := range []string{"session/list", "session/set_config_option"} {
		if busy := call(method, object{}); busy["error"].(object)["message"] != "Prompt already in progress" {
			t.Fatal(method, busy)
		}
	}
	for _, fields := range []object{{"sessionId": id}, {"sessionId": id, "modeId": nil}, {"sessionId": id, "modeId": true}} {
		if bad := call("session/set_mode", fields); bad["error"].(object)["message"] != "Missing modeId" {
			t.Fatal(bad)
		}
	}
	if changed := call("session/set_mode", object{"sessionId": id, "modeId": "auto", "prompt": 123}); changed["error"] != nil || active.PermissionMode() != "auto" {
		t.Fatal(changed)
	}
	write(object{"method": "session/cancel", "params": object{"sessionId": id}})
	if u := read()["params"].(object)["update"].(object); u["sessionUpdate"] != "session_info_update" || u["title"] != "inspect" || strings.Contains(u["updatedAt"].(string), ".") {
		t.Fatal(u)
	}
	if m := read(); m["result"].(map[string]any)["stopReason"] != "cancelled" {
		t.Fatal(m)
	}
	write(object{"id": "old-prompt", "method": "session/prompt", "params": prompt})
	select {
	case <-provider.waiting:
	case <-time.After(5 * time.Second):
		t.Fatal("old prompt did not start")
	}
	write(object{"id": "replace", "method": "session/new", "params": object{"cwd": root}})
	if m := read(); m["id"] != "old-prompt" || m["result"].(object)["stopReason"] != "cancelled" {
		t.Fatal(m)
	}
	replacement := read()["result"].(object)["sessionId"]
	read() // command inventory for the replacement session
	if replacement == id {
		t.Fatal("session ID reused")
	}
	for _, method := range []string{"session/set_mode", "session/set_config_option", "session/cancel", "session/prompt", "session/close"} {
		if r := call(method, object{"sessionId": id}); r["error"].(object)["message"] != "Session is not active" {
			t.Fatal(method, r)
		}
	}
	if r := call("session/set_mode", object{"modeId": "ask"}); r["error"].(object)["message"] != "Missing sessionId" {
		t.Fatal(r)
	}
	if r := call("session/resume", object{"sessionId": id, "cwd": root}); r["result"] == nil {
		t.Fatal(r)
	}
	if r := call("session/set_mode", object{"sessionId": replacement, "modeId": "ask"}); r["error"].(object)["message"] != "Session is not active" {
		t.Fatal(r)
	}
	write(object{"id": "closing-prompt", "method": "session/prompt", "params": prompt})
	select {
	case <-provider.waiting:
	case <-time.After(5 * time.Second):
		t.Fatal("closing prompt did not start")
	}
	write(object{"id": "close", "method": "session/close", "params": object{"sessionId": id}})
	if m := read(); m["id"] != "closing-prompt" || m["result"].(object)["stopReason"] != "cancelled" {
		t.Fatal(m)
	}
	if m := read(); m["id"] != "close" || m["result"] == nil {
		t.Fatal(m)
	}

}

func TestInitializeProtocolVersion(t *testing.T) {
	for _, tc := range []struct {
		params string
		valid  bool
	}{
		{`{"protocolVersion":0}`, true},
		{`{"protocolVersion":1}`, true},
		{`{"protocolVersion":2}`, true},
		{`{"protocolVersion":65535}`, true},
		{`{"protocolVersion":1,"_meta":"future"}`, true},
		{`{"ProtocolVersion":1}`, false},
		{`{"protocolVersion":65536}`, false},
		{`{"protocolVersion":-1}`, false},
		{`{"protocolVersion":1.5}`, false},
		{`{"protocolVersion":"1"}`, false},
		{`{"protocolVersion":null}`, false},
		{`{}`, false},
	} {
		t.Run(tc.params, func(t *testing.T) {
			input := `{"jsonrpc":"2.0","id":1,"method":"initialize","params":` + tc.params + "}\n"
			var output strings.Builder
			opts := Options{Authenticate: func(context.Context) error { return nil }}
			if err := Serve(context.Background(), strings.NewReader(input), &output, opts); err != nil {
				t.Fatal(err)
			}
			var reply struct {
				Result *struct{ ProtocolVersion int }
				Error  *rpcError
			}
			if err := json.Unmarshal([]byte(output.String()), &reply); err != nil {
				t.Fatal(err)
			}
			if tc.valid {
				if reply.Result == nil || reply.Result.ProtocolVersion != 1 || reply.Error != nil {
					t.Fatal(output.String())
				}
			} else if reply.Error == nil || reply.Error.Code != -32602 || reply.Result != nil {
				t.Fatal(output.String())
			}
		})
	}
}

func TestEditorFrameBoundaries(t *testing.T) {
	const limit = 8 << 20
	request := `{"jsonrpc":"2.0","id":6,"method":"session/new"}`
	exact := request + strings.Repeat(" ", limit-len(request))
	input := "\n" + exact + "\n" + exact + " \n" + request + "\n" + request
	var output strings.Builder
	if err := Serve(context.Background(), strings.NewReader(input), &output, Options{}); err != nil {
		t.Fatal(err)
	}
	dec := json.NewDecoder(strings.NewReader(output.String()))
	for _, want := range []struct {
		id   string
		code int
	}{
		{"6", -32600},
		{"null", -32000},
		{"6", -32600},
	} {
		var reply struct {
			ID    json.RawMessage
			Error *rpcError
		}
		if err := dec.Decode(&reply); err != nil {
			t.Fatal(err)
		}
		if string(reply.ID) != want.id || reply.Error == nil || reply.Error.Code != want.code {
			t.Fatalf("id %s, error %+v, want %+v", reply.ID, reply.Error, want)
		}
	}
	if dec.Decode(new(packet)) != io.EOF {
		t.Fatal("unexpected reply after last complete frame")
	}
}

func TestEditorEnvelope(t *testing.T) {
	const pendingInit = "Not initialized. Call initialize first."
	for _, tc := range []struct {
		frame, id, message string
	}{
		{`{"id":1,"method":"session/new"}`, "1", pendingInit},
		{`{"jsonrpc":3,"id":2,"method":"session/new"}`, "2", pendingInit},
		{`{"id":null,"method":"session/new"}`, "null", pendingInit},
		{`{"id":"r","method":"session/new"}`, `"r"`, pendingInit},
		{`{"id":1.5,"method":"session/new"}`, "null", "Parse error"},
		{`{"id":{},"method":"session/new"}`, "null", "Parse error"},
		{`{"id":9223372036854775808,"method":"session/new"}`, "null", "Parse error"},
		{`{"id":3,"method":"session/new","result":null}`, "null", "Parse error"},
		{`{"id":4,"method":null}`, "null", "Parse error"},
		{`{"id":4,"result":{},"error":null}`, "null", "Parse error"},
		{`{"result":{}}`, "null", "Parse error"},
		{`{"id":5,"error":"declined"}`, "", ""},
		{`{"id":5,"error":null}`, "", ""},
		{`{"method":"session/new"}`, "", ""},
	} {
		t.Run(tc.frame, func(t *testing.T) {
			var output strings.Builder
			if err := Serve(context.Background(), strings.NewReader(tc.frame+"\n"), &output, Options{}); err != nil {
				t.Fatal(err)
			}
			if tc.id == "" {
				if output.Len() > 0 {
					t.Fatalf("unexpected reply %s", output.String())
				}
				return
			}
			var reply struct {
				ID    json.RawMessage
				Error *rpcError
			}
			if err := json.Unmarshal([]byte(output.String()), &reply); err != nil {
				t.Fatal(err)
			}
			if string(reply.ID) != tc.id || reply.Error == nil || reply.Error.Code != -32600 || reply.Error.Message != tc.message {
				t.Fatalf("unexpected reply %s", output.String())
			}
		})
	}
}

func TestEditorFrameDepth(t *testing.T) {
	nested := func(levels int) string {
		return strings.Repeat("[", levels) + `"[[\""` + strings.Repeat("]", levels)
	}
	atLimit := nested(256)
	tooDeep := `{"v":` + atLimit + `}`
	input := strings.Join([]string{
		`{"id":1,"method":"session/new","params":` + atLimit + "}",
		`{"id":"r","method":"session/new","params":` + tooDeep + "}",
		`{"method":"session/cancel","params":` + tooDeep + "}",
		`{"id":2,"result":` + tooDeep + "}",
		`{"id":3,"error":` + tooDeep + "}",
		`{"method":"unknown","result":` + tooDeep + "}",
		`{"id":4,"unknown":` + tooDeep + `,"method":"session/new"}`,
	}, "\n") + "\n"
	var output strings.Builder
	if err := Serve(context.Background(), strings.NewReader(input), &output, Options{}); err != nil {
		t.Fatal(err)
	}
	dec := json.NewDecoder(strings.NewReader(output.String()))
	for _, id := range []string{"1", `"r"`, "null", "null", "null", "4"} {
		var reply struct {
			ID    json.RawMessage
			Error rpcError
		}
		if err := dec.Decode(&reply); err != nil {
			t.Fatal(err)
		}
		message := "Frame nests too deeply"
		if id == "1" || id == "4" {
			message = "Not initialized. Call initialize first."
		}
		if string(reply.ID) != id || reply.Error.Code != -32600 || reply.Error.Message != message {
			t.Fatalf("got %s %+v, want %s %q", reply.ID, reply.Error, id, message)
		}
	}
	if dec.Decode(new(packet)) != io.EOF {
		t.Fatal("unexpected extra reply")
	}
}

func TestRestoreRequestErrors(t *testing.T) {
	store, repo := t.TempDir(), t.TempDir()
	held, err := session.Open(store, repo, false)
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()
	if err := held.Append(model.Message{Role: "user", Content: "saved"}); err != nil {
		t.Fatal(err)
	}
	s := server{initialized: true, workspaceRoot: repo, opts: Options{Storage: store, Open: func(ctx context.Context, cwd, id string) (*agent.Agent, error) {
		saved, err := session.OpenWorkspaceID(store, cwd, id)
		if err == nil {
			saved.Close()
			t.Fatal("unexpected successful open")
		}
		return nil, err
	}}}
	for _, method := range []string{"session/load", "session/resume"} {
		for _, tc := range []struct {
			params  string
			code    int
			message string
		}{
			{"", -32602, "Missing params"},
			{"null", -32602, "Invalid hooks"},
			{`{"cwd":"relative"}`, -32602, "Missing sessionId"},
			{`{"sessionID":"x"}`, -32602, "Missing sessionId"},
			{`{"sessionId":12}`, -32602, "Missing sessionId"},
			{`{"sessionId":""}`, -32602, "Session not found"},
			{`{"sessionId":"","cwd":"relative"}`, -32602, "cwd must be an absolute path"},
			{`{"sessionId":"a/b"}`, -32602, "Session not found"},
			{`{"hooks":null}`, -32602, "Invalid hooks"},
			{`{"_meta":{"fx":{"hooks":{"captureContent":7}}}}`, -32602, "Invalid hooks"},
			{`{"hooks":{},"_meta":{"fx":{"hooks":false}}}`, -32602, "Missing sessionId"},
			{`{"sessionId":"` + held.ID() + `"}`, -32603, "Session is busy"},
		} {
			var raw json.RawMessage
			if tc.params != "" {
				raw = json.RawMessage(tc.params)
			}
			_, issue := s.dispatch(context.Background(), packet{Method: method, Params: raw})
			if issue == nil || issue.Code != tc.code || issue.Message != tc.message {
				t.Errorf("%s %s: got %+v, want %d %s", method, tc.params, issue, tc.code, tc.message)
			}
		}
	}
}

func TestEditorTraceDestination(t *testing.T) {
	dir := t.TempDir()
	envPath := filepath.Join(dir, "env.log")
	flagPath := filepath.Join(dir, "nested", "server.log")
	t.Setenv("GX_TRACE_LOG", envPath)
	t.Setenv("GX_TRACE_SCOPES", "acp")
	t.Setenv("GX_TRACE_STDERR", "")
	input := `{"jsonrpc":"2.0","method":"session/cancel","params":` + strings.Repeat("[", 600) + `"private-payload"` + strings.Repeat("]", 600) + "}\n" +
		`{"jsonrpc":"2.0","id":9999,"method":"initialize","params":{"protocolVersion":1}}` + "\n"
	for _, tc := range []struct {
		flag *string
		path string
	}{{&flagPath, flagPath}, {nil, envPath}} {
		var out strings.Builder
		if err := Serve(context.Background(), strings.NewReader(input), &out, Options{LogFile: tc.flag, Authenticate: func(context.Context) error { return nil }}); err != nil {
			t.Fatal(err)
		}
		var reply packet
		if json.Unmarshal([]byte(out.String()), &reply) != nil || string(reply.ID) != "9999" {
			t.Fatal(out.String())
		}
		b, err := os.ReadFile(tc.path)
		if err != nil || !strings.Contains(string(b), "too-deep notification dropped method=session/cancel") || strings.Contains(string(b), "private-payload") {
			t.Fatalf("trace: %q, %v", b, err)
		}
		if tc.flag != nil {
			if _, err := os.Stat(envPath); !os.IsNotExist(err) {
				t.Fatalf("environment destination used with --log-file: %v", err)
			}
		} else if strings.Contains(string(b), "[wiring]") {
			t.Fatal("scope filter ignored")
		}
	}
}

func TestEditorRequestValidation(t *testing.T) {
	s := server{initialized: true}
	for _, tc := range []struct {
		method, params string
		code           int
		message        string
	}{
		{"session/new", "", -32602, "Missing params"},
		{"session/new", "null", -32602, "Invalid hooks"},
		{"session/new", "[]", -32602, "Invalid hooks"},
		{"session/new", `{"cwd":"relative","prompt":42}`, -32602, "cwd must be an absolute path"},
		{"session/set_config_option", "null", -32602, "Params must be object"},
		{"session/set_config_option", `{"prompt":42}`, -32602, "No active session"},
		{"session/prompt", "", -32602, "Missing params"},
		{"session/prompt", "[]", -32602, "No active session"},
		{"unknown", `{"prompt":42}`, -32601, "Method not found"},
	} {
		var params json.RawMessage
		if tc.params != "" {
			params = json.RawMessage(tc.params)
		}
		_, issue := s.dispatch(context.Background(), packet{Method: tc.method, Params: params})
		if issue == nil || issue.Code != tc.code || issue.Message != tc.message {
			t.Errorf("%s %s: got %+v, want %d %s", tc.method, tc.params, issue, tc.code, tc.message)
		}
	}
}

func TestEditorDoesNotExposeEmbeddedMethods(t *testing.T) {
	s := server{initialized: true}
	for _, method := range []string{"session/remove", "libfx/new", "libfx/checkpoint", "libfx/snapshot", "libfx/restore", "libfx/restore_snapshot", "libfx/yield", "libfx/handoff", "libfx/steer", "libfx/withdraw", "libfx/follow_up"} {
		for _, raw := range []string{"[]", "{}", `{"sessionId":"missing"}`} {
			p := packet{Method: method, Params: json.RawMessage(raw)}
			_, issue := s.dispatch(context.Background(), p)
			if issue == nil || issue.Code != -32601 || issue.Message != "Method not found" {
				t.Errorf("%s %s: %+v", method, raw, issue)
			}
		}
	}
}

func TestEditorRejectsAmbiguousFrames(t *testing.T) {
	for _, frame := range []string{
		`{"id":1,"id":2,"method":"session/list"}`,
		`{"id":3,"method":"session/new","params":{"sessionId":"a","session\u0049d":"b"}}`,
		`{"id":4,"method":"session/close","params":{"x":"\ud800"}}`,
		"{\"method\":\"session/close\",\"id\":\"\xff\"}",
	} {
		p, issue := parsePacket([]byte(frame))
		if issue == nil || issue.Code != -32700 || p.ID != nil {
			t.Fatalf("%q: %v %v", frame, p, issue)
		}
	}
}
