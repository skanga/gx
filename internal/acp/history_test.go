package acp

import (
	"encoding/json"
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
