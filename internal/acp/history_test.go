package acp

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"strings"
	"testing"

	"gx/internal/model"
	"gx/internal/session"
	"gx/internal/testutil"
)

func TestListSavedPagesAfterWorkspaceRemoval(t *testing.T) {
	store, repo := t.TempDir(), testutil.Workspace(t)
	for i := 0; i < 101; i++ {
		saved, err := session.Open(store, repo, false)
		if err != nil {
			t.Fatal(err)
		}
		if err := saved.Append(model.Message{Role: "user", Content: "saved"}); err != nil {
			t.Fatal(err)
		}
		if err := saved.Close(); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Remove(repo); err != nil {
		t.Fatal(err)
	}
	srv := server{opts: Options{Storage: store}}
	page := func(params object) object {
		raw, err := json.Marshal(params)
		if err != nil {
			t.Fatal(err)
		}
		result, failure := srv.list(raw)
		if failure != nil {
			t.Fatal(failure)
		}
		return result.(object)
	}
	first := page(object{"cwd": repo})
	rows := first["sessions"].([]object)
	if len(rows) != 100 {
		t.Fatalf("first page: %d", len(rows))
	}
	last := page(object{"cwd": repo, "cursor": first["nextCursor"]})
	next := last["sessions"].([]object)
	if len(next) != 1 || last["nextCursor"] != nil {
		t.Fatal(last)
	}
	for _, r := range rows {
		if r["sessionId"] == next[0]["sessionId"] {
			t.Fatal("repeated session")
		}
	}
	if rows := page(object{"cwd": t.TempDir()})["sessions"].([]object); len(rows) != 0 {
		t.Fatal(rows)
	}
}

func TestListFilterAndCursor(t *testing.T) {
	store, repo := t.TempDir(), testutil.Workspace(t)
	saved, err := session.Open(store, repo, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := saved.Append(model.Message{Role: "user", Content: "fixture"}); err != nil {
		t.Fatal(err)
	}
	if err := saved.Close(); err != nil {
		t.Fatal(err)
	}
	srv := server{opts: Options{Storage: store}}
	for _, tc := range []struct {
		params object
		want   int // -1 means invalid params
	}{
		{object{"cwd": repo + "///"}, 1},
		{object{"cwd": repo + "/missing/.."}, 0},
		{object{"cwd": repo + "/."}, 0},
		{object{"CWD": "relative", "Cursor": 123}, 1},
		{object{"cwd": "relative"}, -1},
		{object{"cursor": "v1:+009_223__372_036_854_775_807:test"}, 1},
		{object{"cursor": "v1:000:test"}, 0},
		{object{"cursor": "v1:-0:test"}, 0},
		{object{"cursor": "v1:-1:test"}, -1},
		{object{"cursor": "v1:1_:test"}, -1},
		{object{"cursor": "v1:+_1:test"}, -1},
		{object{"cursor": "v1:" + strings.Repeat("0", 320) + ":test"}, -1},
		{object{"cursor": "v1:0:.."}, -1},
		{object{"cursor": ""}, -1},
	} {
		raw, err := json.Marshal(tc.params)
		if err != nil {
			t.Fatal(err)
		}
		result, issue := srv.list(raw)
		if tc.want == -1 {
			if issue == nil || issue.Code != -32602 {
				t.Errorf("%s: expected invalid params, got %v", raw, issue)
			}
		} else if issue != nil || len(result.(object)["sessions"].([]object)) != tc.want {
			t.Errorf("%s: got %v, %v; want %d sessions", raw, result, issue, tc.want)
		}
	}
}

func TestToolArgumentsShownToEditor(t *testing.T) {
	call := model.Call{ID: "fetch", Name: "web_fetch", Arguments: `{"url":"https://user:pass@example.com/path?q=ok&token=private","headers":[{"authorization":"Bearer private"}],"count":9007199254740993}`}
	input := toolUpdate(call, "started", "")["rawInput"].(map[string]any)
	if input["url"] != "https://[redacted]@example.com/path?q=ok&token=[redacted]" || input["headers"].([]any)[0].(map[string]any)["authorization"] != "[REDACTED]" || input["count"].(json.Number).String() != "9007199254740993" {
		t.Fatal(input)
	}
}

func TestShellCardPreview(t *testing.T) {
	const marker = "... output truncated ..."
	prefix := strings.Repeat("x", 199)
	for _, tc := range []struct {
		delta string
		cut   bool
		want  string
	}{
		{"line\n", false, "line\n"},
		{"", false, ""},
		{"tail\n", true, "tail\n" + marker},
		{prefix + "é", false, prefix + "\n" + marker},
		{"binary\x00data", true, "binary or non-utf8 tool output omitted"},
	} {
		raw, err := json.Marshal(object{"state": "completed", "output_delta": tc.delta, "output_truncated": tc.cut, "notice": "startup notice"})
		if err != nil {
			t.Fatal(err)
		}
		card := toolUpdate(model.Call{Name: "shell"}, "completed", string(raw))
		got := card["content"].([]object)[0]["content"].(object)["text"]
		if got != "startup notice\n"+tc.want {
			t.Errorf("preview for %q = %q", tc.delta, got)
		}
	}
}

func TestReplayInterruptedEdit(t *testing.T) {
	saved, err := session.Open(t.TempDir(), testutil.Workspace(t), false)
	if err != nil {
		t.Fatal(err)
	}
	defer saved.Close()
	edit := model.Call{ID: "edit", Name: "edit_file", Arguments: `{"path":"add.go"}`}
	pending := model.Call{ID: "pending", Name: "shell", Arguments: `{"command":"go test"}`}
	for _, m := range []model.Message{
		{Role: "user", Content: "Fix it"},
		{Role: "assistant", Calls: []model.Call{edit}},
		{Role: "tool", ToolCallID: edit.ID, Content: "Edited add.go"},
		{Role: "assistant", Content: "Checking.", Calls: []model.Call{pending}, InterruptedTool: true},
		{Role: "tool", ToolCallID: pending.ID, Content: "aborted by user", ToolFailed: true, InterruptedTool: true},
	} {
		if err := saved.Append(m); err != nil {
			t.Fatal(err)
		}
	}
	if err := saved.MarkInterrupted(""); err != nil {
		t.Fatal(err)
	}
	var wire bytes.Buffer
	s := server{out: json.NewEncoder(&wire)}
	if err := s.replay(saved); err != nil {
		t.Fatal(err)
	}
	var events []string
	decoder := json.NewDecoder(&wire)
	for {
		var packet struct {
			Params struct {
				Update struct {
					SessionUpdate, ToolCallID, Title, Status string
					Content                                  json.RawMessage
				}
			}
		}
		if err := decoder.Decode(&packet); err == io.EOF {
			break
		} else if err != nil {
			t.Fatal(err)
		}
		u := packet.Params.Update
		if u.ToolCallID != "" {
			events = append(events, u.ToolCallID+" "+u.Status+" "+u.Title)
		} else if u.SessionUpdate == "agent_message_chunk" {
			var block struct{ Text string }
			if err := json.Unmarshal(u.Content, &block); err != nil {
				t.Fatal(err)
			}
			events = append(events, block.Text)
		}
	}
	if got := strings.Join(events, "|"); got != "edit pending Editing|edit completed |Checking.|Cancelled" {
		t.Fatal(got)
	}
}

func TestReadFirstCommandsOutputAfterSecondCommandAndReload(t *testing.T) {
	store, repo := t.TempDir(), testutil.Workspace(t)
	saved, err := session.Open(store, repo, false)
	if err != nil {
		t.Fatal(err)
	}
	record := func(call model.Call, result string) {
		t.Helper()
		if err := saved.Append(model.Message{Role: "assistant", Calls: []model.Call{call}}); err != nil {
			t.Fatal(err)
		}
		if err := saved.Start(call, "allowed"); err != nil {
			t.Fatal(err)
		}
		if err := saved.Finish(call.ID, "completed", result, nil); err != nil {
			t.Fatal(err)
		}
	}
	record(model.Call{ID: "first", Name: "shell", Arguments: `{"action":"run","command":"go test ./..."}`}, `{"exit_code":1,"output":"first failed"}`)
	record(model.Call{ID: "second", Name: "shell", Arguments: `{"action":"run","command":"go vet ./..."}`}, `{"exit_code":0,"output":"second passed"}`)
	args, _ := json.Marshal(object{"request": object{"handle": session.ShellOutputHandle("first failed"), "query": "failed"}})
	read := model.Call{ID: "read-first", Name: "read_tool_result", Arguments: string(args)}
	want := `Searching go test ./... output for "failed"`
	card := toolUpdate(read, "started", "")
	nameOutputSource(card, saved.Operations(), repo)
	if card["title"] != want {
		t.Fatal(card)
	}
	record(read, "first failed")
	id := saved.ID()
	if err := saved.Close(); err != nil {
		t.Fatal(err)
	}
	saved, err = session.OpenID(store, repo, id)
	if err != nil {
		t.Fatal(err)
	}
	defer saved.Close()
	var wire bytes.Buffer
	srv := server{out: json.NewEncoder(&wire)}
	if err := srv.replay(saved); err != nil {
		t.Fatal(err)
	}
	encoded, _ := json.Marshal(want)
	if !bytes.Contains(wire.Bytes(), encoded) {
		t.Fatalf("missing %s in %s", encoded, wire.Bytes())
	}
}

func TestEditorMessageBoundaries(t *testing.T) {
	var ids []string
	output := editorText{breaks: 2, update: func(event object) { ids = append(ids, event["messageId"].(string)) }}
	output.chunk("hello", false)
	output.chunk(" there", false)
	output.chunk("notice", true)
	output.chunk("answer", false)
	output.finish()
	output.chunk("next", false)
	if len(ids) != 5 || ids[0] != ids[1] {
		t.Fatal(ids)
	}
	seen := map[string]bool{}
	for _, id := range ids[1:] {
		if len(id) != 32 || strings.Trim(id, "0123456789abcdef") != "" || seen[id] {
			t.Fatal(ids)
		}
		seen[id] = true
	}
}

func TestToolCardPreview(t *testing.T) {
	prefix := strings.Repeat("x", 199)
	denied := `{"error":{"type":"tool_permission_denied","message":"` + prefix + `"}}`
	held := strings.Replace(denied, "tool_permission_denied", "tool_review_held", 1)
	for _, tc := range []struct{ status, result, want string }{
		{"completed", prefix + "é", prefix},
		{"error", prefix + "é", prefix},
		{"completed", prefix + "xy\x00", "binary or non-utf8 tool output omitted"},
		{"error", "invalid\xff", "binary or non-utf8 tool output omitted"},
		{"denied", denied, denied},
		{"error", held, held},
		{"completed", held, held[:200]},
	} {
		card := toolUpdate(model.Call{Name: "read_file"}, tc.status, tc.result)
		got := card["content"].([]object)[0]["content"].(object)["text"]
		if got != tc.want {
			t.Errorf("%s: got %q, want %q", tc.status, got, tc.want)
		}
	}
}

func TestShellCardSnapshotFields(t *testing.T) {
	for _, tc := range []struct{ raw, want string }{
		{`{"state":"","output_delta":"yes"}`, "yes"},
		{`{"state":"ok","output_delta":"yes","Output_delta":"oops"}`, "yes"},
		{`{"state":"ok","output_delta":"yes","notice":null}`, "yes"},
		{`{"state":"ok","output_delta":"yes","notice":"startup"}`, "startup\nyes"},
		{`{"State":"ok","output_delta":"yes"}`, ""},
		{`{"state":null,"output_delta":"yes"}`, ""},
		{`{"state":"ok","output_delta":"yes","output_truncated":null}`, ""},
		{`{"state":"ok","output_delta":"yes","notice":false}`, ""},
		{`{"state":"ok","output_delta":"cut`, ""},
	} {
		card := toolUpdate(model.Call{Name: "shell"}, "completed", tc.raw)
		got := card["content"].([]object)[0]["content"].(object)["text"]
		want := tc.want
		if want == "" {
			want = tc.raw
		}
		if got != want {
			t.Errorf("%s: got %q, want %q", tc.raw, got, want)
		}
	}
}
