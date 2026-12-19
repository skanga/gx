package acp

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"testing"

	"gx/internal/agent"
	"gx/internal/model"
	"gx/internal/session"
	"gx/internal/testutil"
	"gx/internal/workspace"
)

func memoryEditorFixture(t *testing.T, out io.Writer) *server {
	t.Helper()
	root := testutil.Workspace(t)
	s := server{out: json.NewEncoder(out), workspaceRoot: root, parked: map[string]session.MemoryEditorRecord{}}
	s.opts = Options{Storage: t.TempDir(), HostWorkspace: root, MemorySessions: true, Authenticate: func(context.Context) error { return nil }, Open: func(ctx context.Context, cwd, id string) (*agent.Agent, error) {
		if id != "" {
			t.Fatal("in-memory session reached disk lookup")
		}
		w, err := workspace.Open(cwd, "")
		if err != nil {
			return nil, err
		}
		saved, err := session.NewMemorySession(w.Root)
		return &agent.Agent{Session: saved, Workspace: w, Provider: &editorProvider{}, Mode: "ask"}, err
	}}
	t.Cleanup(func() { s.endSession("exit", nil) })
	return &s
}

func TestMemoryEditorSwitchAndRemove(t *testing.T) {
	var output strings.Builder
	s := memoryEditorFixture(t, &output)
	s.initialized = true
	call := func(method string, params object, code int) any {
		t.Helper()
		raw, err := json.Marshal(params)
		if err != nil {
			t.Fatal(err)
		}
		result, issue := s.dispatch(context.Background(), packet{Method: method, Params: raw})
		if issue != nil && issue.Code != code || issue == nil && code != 0 {
			t.Fatalf("%s: %v, expected %d", method, issue, code)
		}
		return result
	}
	first := call("session/new", object{}, 0).(object)["sessionId"]
	if err := s.active.a.Session.Append(model.Message{Role: "user", Content: "first conversation"}); err != nil {
		t.Fatal(err)
	}
	second := call("session/new", object{}, 0).(object)["sessionId"]
	if first == second {
		t.Fatal("session id reused")
	}
	call("session/remove", object{"sessionID": second}, -32602)
	call("session/load", object{"sessionId": "absent"}, -32602)
	if s.active.a.Session.ID() != second {
		t.Fatal("invalid request replaced the active session")
	}
	call("session/load", object{"sessionId": first}, 0)
	if !strings.Contains(output.String(), "first conversation") {
		t.Fatal("missing replay", output.String())
	}
	output.Reset()
	call("session/close", object{"sessionId": first}, 0)
	call("session/resume", object{"sessionId": first}, 0)
	if strings.Contains(output.String(), "user_message_chunk") {
		t.Fatal("resume replayed history")
	}
	if got := s.active.a.Session.Messages(); len(got) != 1 || got[0].Content != "first conversation" {
		t.Fatal(got)
	}
	s.active.done = make(chan struct{})
	call("session/remove", object{"sessionId": first}, -32600)
	close(s.active.done)
	call("session/remove", object{"sessionId": second}, 0)
	call("session/remove", object{"sessionId": first}, 0)
	if s.active != nil || len(s.parked) != 0 {
		t.Fatal("removed session retained")
	}
	call("session/load", object{"sessionId": first}, -32602)
}

func TestMemoryEditorCatalog(t *testing.T) {
	root := testutil.Workspace(t)
	s := server{opts: Options{Storage: t.TempDir()}, out: json.NewEncoder(io.Discard), parked: map[string]session.MemoryEditorRecord{}}
	for i := 0; i < 101; i++ {
		s.parked[fmt.Sprintf("item-%03d", i)] = session.MemoryEditorRecord{Workspace: root, Updated: 1}
	}
	page := func(filter object) object {
		t.Helper()
		raw, err := json.Marshal(filter)
		if err != nil {
			t.Fatal(err)
		}
		result, issue := s.list(raw)
		if issue != nil {
			t.Fatal(issue)
		}
		return result.(object)
	}
	first := page(object{"cwd": root + "///"})
	if len(first["sessions"].([]object)) != 100 || first["nextCursor"] != "v1:1:item-001" {
		t.Fatal("wrong first page", first["nextCursor"])
	}
	second := page(object{"cursor": first["nextCursor"]})["sessions"].([]object)
	if len(second) != 1 || second[0]["sessionId"] != "item-000" {
		t.Fatal(second)
	}
	if len(page(object{"cwd": root + "/."})["sessions"].([]object)) != 0 {
		t.Fatal("matched different workspace")
	}
	for _, tc := range []struct {
		stamp int64
		want  string
	}{{-1, ""}, {0, "1970-01-01T00:00:00Z"}, {1700000000000, "2023-11-14T22:13:20Z"}, {253402300799999, "9999-12-31T23:59:59Z"}, {253402300800000, ""}} {
		s.parked = map[string]session.MemoryEditorRecord{"item": {Workspace: root, Updated: tc.stamp}}
		row := page(object{})["sessions"].([]object)[0]
		if got, _ := row["updatedAt"].(string); got != tc.want {
			t.Fatal(tc, row)
		}
	}
}

func TestEmbeddedInstructionsNegotiation(t *testing.T) {
	s := memoryEditorFixture(t, io.Discard)
	call := func(method string, params object) (any, *rpcError) {
		raw, err := json.Marshal(params)
		if err != nil {
			t.Fatal(err)
		}
		return s.dispatch(context.Background(), packet{Method: method, Params: raw})
	}
	init := func(lib object) *rpcError {
		_, issue := call("initialize", object{"protocolVersion": 1, "clientCapabilities": object{"libfx": lib}, "_meta": object{"fx": object{"terminal": false}}})
		return issue
	}
	for _, bad := range []object{{"instructions": false}, {"instructions": strings.Repeat("x", 65537)}, {"tools": []object{{"name": "invalid tool"}}}} {
		if issue := init(bad); issue == nil || issue.Code != -32602 || s.initialized {
			t.Fatal("accepted invalid host options")
		}
	}
	if issue := init(object{"instructions": "Host text."}); issue != nil {
		t.Fatal(issue)
	}
	result, issue := call("session/new", object{"systemPrompt": []object{{"type": "text", "text": "Editor text."}}})
	if issue != nil {
		t.Fatal(issue)
	}
	id := result.(object)["sessionId"]
	if got := s.active.a.EditorInstructions; got != "Host text.\n\n<client_instructions>\nEditor text.\n</client_instructions>" {
		t.Fatal(got)
	}
	if _, issue := call("session/close", object{"sessionId": id}); issue != nil {
		t.Fatal(issue)
	}
	if _, issue := call("session/resume", object{"sessionId": id}); issue != nil {
		t.Fatal(issue)
	}
	if got, err := s.active.a.Session.ClientPrompt(); err != nil || got != "Editor text." {
		t.Fatal("host text entered saved client prompt", got, err)
	}
}
