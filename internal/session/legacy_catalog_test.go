package session

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"gx/internal/model"
	"gx/internal/testutil"
)

func TestLegacyCatalogPagination(t *testing.T) {
	root, repo := t.TempDir(), testutil.Workspace(t)
	requireOK(t, os.CopyFS(root, os.DirFS("../../testdata/legacy-session")))
	const id = "IerT7Kltrcr8"
	dir := filepath.Join(root, "sessions", id)
	header := filepath.Join(dir, "session.json")
	data, err := os.ReadFile(header)
	requireOK(t, err)
	var meta map[string]any
	requireOK(t, json.Unmarshal(data, &meta))
	meta["workspace_root"] = repo
	data, err = json.Marshal(meta)
	requireOK(t, err)
	requireOK(t, os.WriteFile(header, data, 0600))

	broken := filepath.Join(root, "sessions", "broken")
	requireOK(t, os.Mkdir(broken, 0700))
	requireOK(t, os.WriteFile(filepath.Join(broken, "session.json"), []byte("{"), 0600))
	page, err := SavedPage(root, repo, false, 10, "")
	requireOK(t, err)
	if page.Count != 1 || page.Skipped != 1 || page.Sessions[0].ID != id || page.Sessions[0].Turns != 2 {
		t.Fatalf("workspace catalog: %+v", page)
	}
	first, err := SavedPage(root, repo, true, 1, "")
	requireOK(t, err)
	second, err := SavedPage(root, repo, true, 1, first.Cursor)
	requireOK(t, err)
	if !first.More || first.Cursor == "" || second.More || second.Count != 1 || first.Sessions[0].ID == second.Sessions[0].ID {
		t.Fatalf("pages: %+v %+v", first, second)
	}
	rows, err := json.Marshal(append(first.Sessions, second.Sessions...))
	requireOK(t, err)
	if !strings.Contains(string(rows), `"workspace_root":null`) {
		t.Fatalf("unknown workspace: %s", rows)
	}
}

func TestEditorPagesKeepLegacySessionsAndRereadNativeSessions(t *testing.T) {
	root, workspace := t.TempDir(), testutil.Workspace(t)
	requireOK(t, os.CopyFS(root, os.DirFS("../../testdata/legacy-session")))
	const legacyID = "IerT7Kltrcr8"
	legacy := filepath.Join(root, "sessions", legacyID)
	header := filepath.Join(legacy, "session.json")
	data, err := os.ReadFile(header)
	requireOK(t, err)
	var meta map[string]any
	requireOK(t, json.Unmarshal(data, &meta))
	meta["updated_at_ms"] = 1
	data, err = json.Marshal(meta)
	requireOK(t, err)
	requireOK(t, os.WriteFile(header, data, 0600))
	var paths []string
	for i := 0; i < 2; i++ {
		s := newSession(t, root, workspace)
		requireOK(t, s.Append(model.Message{Role: "user", Content: "native"}))
		requireOK(t, s.Close())
		paths = append(paths, s.path)
	}
	var listing EditorListing
	first, err := listing.SavedWorkspacePage(root, "", 1, 0, "")
	requireOK(t, err)
	if !first.More || first.Count != 1 || first.Sessions[0].ID == legacyID {
		t.Fatalf("first page: %+v", first)
	}
	after, id, err := ParseEditorCursor(first.Cursor)
	requireOK(t, err)
	requireOK(t, os.RemoveAll(legacy))
	for _, path := range paths {
		requireOK(t, os.Remove(path))
	}
	last, err := listing.SavedWorkspacePage(root, "", 1, after, id)
	requireOK(t, err)
	if last.More || last.Count != 1 || last.Sessions[0].ID != legacyID {
		t.Fatalf("continued page: %+v", last)
	}
	again, err := listing.SavedWorkspacePage(root, "", 1, after, id)
	requireOK(t, err)
	if again.Count != 0 {
		t.Fatalf("finished listing retained deleted rows: %+v", again)
	}
}

func TestLegacyResumeRefusesUnsupportedRulesBeforePublishing(t *testing.T) {
	root, repo := t.TempDir(), testutil.Workspace(t)
	requireOK(t, os.CopyFS(root, os.DirFS("../../testdata/legacy-session")))
	const id = "IerT7Kltrcr8"
	dir := filepath.Join(root, "sessions", id)
	header := filepath.Join(dir, "session.json")
	data, err := os.ReadFile(header)
	requireOK(t, err)
	var meta map[string]any
	requireOK(t, json.Unmarshal(data, &meta))
	meta["origin_workspace_root"], meta["workspace_root"] = repo, repo
	data, err = json.Marshal(meta)
	requireOK(t, err)
	requireOK(t, os.WriteFile(header, data, 0600))
	rules := filepath.Join(dir, "permissions.json")
	requireOK(t, os.WriteFile(rules, []byte(`{"schema_version":2,"rules":[{"decision":"deny"}]}`), 0600))
	if _, err = Inspect(root, repo, id, 0); err == nil || !strings.Contains(err.Error(), "permissions.json can't be read (InvalidPermissionState)") {
		t.Fatalf("inspection error %v", err)
	}
	if _, err = OpenStoredID(root, repo, id); err == nil || !strings.Contains(err.Error(), "permissions.json can't be read (InvalidPermissionState)") {
		t.Fatalf("unexpected error %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "sessions", repositoryKey(repo), id+".json")); !os.IsNotExist(err) {
		t.Fatalf("partial import: %v", err)
	}
	summary, err := LatestSummary(root, repo)
	requireOK(t, err)
	if summary.Turns != 2 || summary.ID != id {
		t.Fatalf("lost legacy session: %+v", summary)
	}

	requireOK(t, os.WriteFile(rules, []byte(`{"schema_version":3,"next_generation":1,"rules":[]}`), 0600))
	_, err = Inspect(root, repo, id, 0)
	requireOK(t, err)
	if _, err = OpenStoredID(root, repo, id); err == nil || !strings.Contains(err.Error(), "permissions.json can't be migrated") {
		t.Fatalf("unknown permission schema import error %v", err)
	}
	requireOK(t, os.WriteFile(rules, []byte(`{"schema_version":2,"next_generation":1,"rules":[]}`), 0600))
	remember := filepath.Join(root, "continue")
	requireOK(t, os.Mkdir(remember, 0700))
	requireOK(t, os.WriteFile(filepath.Join(remember, repositoryKey(repo)), []byte(id+"\n"), 0600))
	remembered, err := RememberedSession(root, repo)
	requireOK(t, err)
	if remembered != id {
		t.Fatalf("remembered %q", remembered)
	}
	s, err := OpenWorkspaceID(root, repo, id)
	requireOK(t, err)
	defer s.Close()
	if s.SavedModel("gateway:fixture") != meta["model"] {
		t.Fatalf("lost model: %s", s.SavedModel("gateway:fixture"))
	}
}

func TestInlineLegacyHistory(t *testing.T) {
	root, repo := t.TempDir(), t.TempDir()
	id := "legacy-conversation"
	dir := filepath.Join(root, "sessions", id)
	requireOK(t, os.MkdirAll(dir, 0700))
	header := map[string]any{"schema_version": 1, "id": id, "workspace_root": repo, "conversation_language": "en", "created_at_ms": 1, "updated_at_ms": 2, "total_input_tokens": 20, "total_output_tokens": 5, "history_len": 1}
	turn := map[string]any{"kind": "assistant", "user": map[string]any{"text": "question", "images": []any{}}, "assistant": "reply"}
	header["history"] = []any{turn}
	save := func() {
		t.Helper()
		data, err := json.Marshal(header)
		requireOK(t, err)
		requireOK(t, os.WriteFile(filepath.Join(dir, "session.json"), data, 0600))
	}
	turn["execution"] = map[string]any{"tool_steps": []any{map[string]any{"calls": []any{"original call"}}}}
	save()
	if _, err := OpenStoredID(root, repo, id); !errors.Is(err, ErrUnsupportedVersion) {
		t.Fatal(err)
	}
	if _, err := openSnapshot(root, repo, id); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("partial import committed: %v", err)
	}
	delete(turn, "execution")
	save()
	detail, err := Inspect(root, repo, id, 0)
	requireOK(t, err)
	if len(detail.History) != 1 || detail.History[0].User.Text != "question" || detail.History[0].Assistant == nil || *detail.History[0].Assistant != "reply" {
		t.Fatal(detail)
	}
	s, err := OpenStoredID(root, repo, id)
	requireOK(t, err)
	defer s.Close()
	u := s.state.ImportedUsage
	if u == nil || u.Input == nil || *u.Input != 20 || u.Output == nil || *u.Output != 5 || len(s.state.TurnSeals) != 1 {
		t.Fatal(u, s.state.TurnSeals)
	}
}

func TestInlineInterruptionDetails(t *testing.T) {
	root, repo := t.TempDir(), t.TempDir()
	const id = "inline-interrupted"
	dir := filepath.Join(root, "sessions", id)
	requireOK(t, os.MkdirAll(dir, 0700))
	type obj = map[string]any
	turn := func(text string, reply any) obj {
		return obj{"kind": "interrupted", "user": obj{"text": text, "images": []any{}}, "assistant": reply, "tool_call": nil, "completed_tool_names": []string{}}
	}
	stopped := turn("stop", "partial")
	stopped["tool_call"] = obj{"id": "waiting", "name": "read_file", "arguments_json": `{"path":"a"}`, "provider_result": "saved tool context"}
	stopped["completed_tool_names"] = []string{"list_files", "list_files"}
	stopped["cancellation_origin"] = "compaction"
	failed := turn("failed", nil)
	failed["terminal_reason"] = "failed"
	data, err := json.Marshal(obj{"schema_version": 1, "id": id, "workspace_root": repo, "conversation_language": "en", "history_len": 3, "history": []obj{stopped, failed, turn("empty", "")}})
	requireOK(t, err)
	requireOK(t, os.WriteFile(filepath.Join(dir, "session.json"), data, 0600))
	check := func() {
		t.Helper()
		d, err := Inspect(root, repo, id, 0)
		requireOK(t, err)
		if len(d.History) != 3 {
			t.Fatal(d.History)
		}
		transcript, err := json.Marshal(d)
		requireOK(t, err)
		for _, field := range []string{`"terminal_reason"`, `"cancellation_origin"`, `"provider_result"`} {
			if strings.Contains(string(transcript), field) {
				t.Fatalf("unexpected %s in interrupted session detail: %s", field, transcript)
			}
		}
		first := d.History[0]
		if first.Kind != "interrupted" || first.TerminalReason != "cancelled" || first.CancellationOrigin != "compaction" || first.Assistant == nil || *first.Assistant != "partial" || first.Call == nil || string(first.Call.ProviderResult) != `"saved tool context"` || first.Call.ID != "waiting" || first.Call.Arguments != `{"path":"a"}` || !slices.Equal(first.Completed, []string{"list_files", "list_files"}) {
			t.Fatalf("incorrect interrupted turn: %+v", first)
		}
		if d.History[1].TerminalReason != "failed" || d.History[1].Assistant != nil || d.History[2].Assistant == nil || *d.History[2].Assistant != "" {
			t.Fatal(d.History)
		}
	}
	check()
	s, err := OpenStoredID(root, repo, id)
	requireOK(t, err)
	if s.HasPendingTurn() || len(s.state.Operations) != 1 || s.state.Operations[0].Status != "cancelled" {
		t.Fatal(s.state.Operations)
	}
	requireOK(t, s.Close())
	requireOK(t, os.RemoveAll(dir))
	check()
}

func TestInlineExecutionAcrossResume(t *testing.T) {
	for _, version := range []int{1, 2, 3} {
		t.Run(strconv.Itoa(version), func(t *testing.T) {
			root, repo := t.TempDir(), t.TempDir()
			const id = "inline-execution"
			dir := filepath.Join(root, "sessions", id)
			requireOK(t, os.MkdirAll(dir, 0700))
			type obj = map[string]any
			args := "{}"
			if version == 1 {
				args = `{"depth":1,"depth":2}`
			}
			call := obj{"id": "call_read", "name": "read_file", "arguments_json": args}
			result := obj{"tool_call_id": "call_read", "tool_name": "read_file", "status": "success", "output": "wrote", "output_bytes": 5, "stored_output_bytes": 5, "truncated": false, "provider_native": false, "created_at_ms": 1}
			if version >= 2 {
				result["permission_feedback"] = []string{"read it"}
			}
			steering := []any{"legacy steer"}
			if version == 3 {
				steering = []any{obj{"text": "legacy steer", "assistant_prefix": "before tools", "after_tool_step_count": 0}}
			}
			calls, results := []obj{call}, []obj{result}
			if version == 3 {
				second := maps.Clone(result)
				second["tool_call_id"], second["tool_name"], second["provider_native"] = "native", "lookup", true
				calls = append(calls, obj{"id": "native", "name": "lookup", "arguments_json": "[1]"})
				results = []obj{second, result}
			}
			execution := obj{"schema_version": version, "tool_steps": []any{obj{"assistant": "checking", "tool_calls": calls, "tool_results": results}}, "files": []obj{{"path": "main.go", "tool_call_id": "call_read", "tool_name": "read_file", "action": "read", "status": "success", "stale": false, "model_view_covers_full_file": false}}, "steering": steering}
			turn := obj{"kind": "assistant", "user": obj{"text": "inspect", "images": []any{}}, "assistant": "done", "execution": execution}
			if version == 3 {
				turn["kind"] = "interrupted"
				turn["tool_call"] = nil
				turn["completed_tool_names"] = []string{"read_file"}
			}
			data, err := json.Marshal(obj{"schema_version": 1, "id": id, "workspace_root": repo, "history_len": 1, "history": []obj{turn}})
			requireOK(t, err)
			requireOK(t, os.WriteFile(filepath.Join(dir, "session.json"), data, 0600))
			check := func() {
				t.Helper()
				d, err := Inspect(root, repo, id, 0)
				requireOK(t, err)
				x := d.History[0].Execution
				if d.History[0].Assistant == nil || *d.History[0].Assistant != "done" || len(x.Steps) != 1 || len(x.Files) != 1 || x.Files[0].Path != "main.go" || len(x.Steering) != 1 || x.Steering[0].Text != "legacy steer" {
					t.Fatalf("turn %+v, execution %+v", d.History[0], x)
				}
				s := x.Steps[0]
				if s.Assistant == nil || *s.Assistant != "checking" || len(s.Calls) != len(calls) || s.Calls[0].Arguments != "{}" || len(s.Results) != len(results) {
					t.Fatal(s)
				}
				r := s.Results[len(results)-1]
				if version == 3 && (s.Calls[1].Arguments != "[1]" || s.Results[0].ID != "native" || !s.Results[0].ProviderNative) {
					t.Fatal(s)
				}
				if version == 1 {
					if r.Status != "failure" || !strings.Contains(r.Output, "Tool arguments were not valid JSON.") {
						t.Fatal(r)
					}
				} else if r.Status != "success" || r.Output != "wrote" || !slices.Equal(r.Feedback, []string{"read it"}) {
					t.Fatal(r)
				}
				if version == 3 {
					if x.Steering[0].After != 0 || x.Steering[0].Prefix == nil || *x.Steering[0].Prefix != "before tools" {
						t.Fatal(x.Steering)
					}
				} else if x.Steering[0].After != 1 {
					t.Fatal(x.Steering)
				}
			}
			check()
			s, err := OpenStoredID(root, repo, id)
			requireOK(t, err)
			if len(s.state.Operations) != len(results) || !s.state.Operations[0].Legacy.HasBody {
				t.Fatal(s.state.Operations)
			}
			requireOK(t, s.Close())
			requireOK(t, os.RemoveAll(dir))
			check()
		})
	}
}

func TestLegacyInterruptedTurnWithOmittedFields(t *testing.T) {
	for _, version := range []string{"1", "2"} {
		t.Run(version, func(t *testing.T) {
			root, repo := t.TempDir(), t.TempDir()
			const id = "legacy-interrupted"
			dir := filepath.Join(root, "sessions", id)
			requireOK(t, os.MkdirAll(dir, 0700))
			workspace, err := json.Marshal(repo)
			requireOK(t, err)
			header := `{"schema_version":` + version + `,"id":"legacy-interrupted","created_at_ms":1,"updated_at_ms":2,"conversation_language":"en","workspace_root":` + string(workspace) + `,"history_len":1,"history":[{"kind":"interrupted","user":{"text":"check"}}]}`
			requireOK(t, os.WriteFile(filepath.Join(dir, "session.json"), []byte(header), 0600))
			check := func() {
				t.Helper()
				d, err := Inspect(root, repo, id, 0)
				requireOK(t, err)
				if len(d.History) != 1 {
					t.Fatalf("history = %+v", d.History)
				}
				turn := d.History[0]
				if turn.Kind != "interrupted" || turn.User.Text != "check" || turn.Assistant != nil || turn.InterruptedTools == nil || turn.InterruptedTools.Completed == nil || len(turn.InterruptedTools.Completed) != 0 {
					t.Fatalf("interrupted turn = %+v", turn)
				}
			}
			check()
			s, err := OpenStoredID(root, repo, id)
			requireOK(t, err)
			requireOK(t, s.Close())
			requireOK(t, os.RemoveAll(dir))
			check()
		})
	}
}

func TestLegacyInterruptedToolArgumentRepair(t *testing.T) {
	root, repo := t.TempDir(), t.TempDir()
	const id = "legacy-call"
	dir := filepath.Join(root, "sessions", id)
	requireOK(t, os.MkdirAll(dir, 0700))
	cases := []struct{ args, provider, want string }{
		{`{"depth":1,"depth":2}`, "", "{}"},
		{"", "", "{}"},
		{"[1]", "", "{}"},
		{"[1]", "receipt", "[1]"},
		{"{", "receipt", "{}"},
		{` {"depth":2} `, "", ` {"depth":2} `},
	}
	var turns []any
	for _, tc := range cases {
		call := map[string]string{"id": "call", "name": "glob_files", "arguments_json": tc.args}
		if tc.provider != "" {
			call["provider_result"] = tc.provider
		}
		turns = append(turns, map[string]any{"kind": "interrupted", "user": map[string]string{"text": "inspect"}, "tool_call": call})
	}
	data, err := json.Marshal(map[string]any{"schema_version": 1, "id": id, "workspace_root": repo, "history_len": len(turns), "history": turns})
	requireOK(t, err)
	requireOK(t, os.WriteFile(filepath.Join(dir, "session.json"), data, 0600))
	d, err := Inspect(root, repo, id, 0)
	requireOK(t, err)
	if len(d.History) != len(cases) {
		t.Fatalf("got %d turns", len(d.History))
	}
	for i, turn := range d.History {
		if turn.InterruptedTools == nil || turn.Call == nil || turn.Call.Arguments != cases[i].want {
			t.Errorf("turn %d interrupted call = %+v, want arguments %q", i, turn.InterruptedTools, cases[i].want)
		}
	}
}

func TestLegacyInterruptedNullFields(t *testing.T) {
	for _, tc := range []struct {
		field string
		valid bool
	}{
		{`"completed_tool_names":null`, true},
		{`"completed_tool_names":[null]`, false},
		{`"terminal_reason":null`, false},
		{`"cancellation_origin":null`, false},
	} {
		turn := json.RawMessage(`{"kind":"interrupted","user":{"text":"check"},` + tc.field + `}`)
		for _, version := range []int{1, 2} {
			header := legacyHeader{Version: version, History: []json.RawMessage{turn}}
			err := header.readInlineTurns(false, func(int64, string, json.RawMessage) error { return nil })
			if tc.valid && err != nil || !tc.valid && !errors.Is(err, ErrInvalidSessionFormat) {
				t.Errorf("schema %d, %s: %v", version, tc.field, err)
			}
		}
	}
}

func TestInlineBackgroundCommandRecord(t *testing.T) {
	root, repo := t.TempDir(), t.TempDir()
	const id = "legacy-background"
	dir := filepath.Join(root, "sessions", id)
	requireOK(t, os.MkdirAll(dir, 0700))
	workspace, err := json.Marshal(repo)
	requireOK(t, err)
	header := `{"workspace_root":` + string(workspace) + `,"schema_version":2,"id":"legacy-background","history_len":2,"history":[{"kind":"background_command","user":{"text":"run"},"log_path":"/tmp/log","expect_url":false,"background_record_id":"00112233445566778899aabbccddeeff"},{"kind":"background_command","user":{"text":"run again"},"assistant":"Started.\n","log_path":"","expect_url":true,"url":"http://localhost/"}]}`
	requireOK(t, os.WriteFile(filepath.Join(dir, "session.json"), []byte(header), 0600))
	s, err := OpenStoredID(root, repo, id)
	requireOK(t, err)
	requireOK(t, s.Close())
	requireOK(t, os.RemoveAll(dir))
	d, err := Inspect(root, repo, id, 0)
	requireOK(t, err)
	want := []string{"[Historical command record: fx no longer owns or controls this process; former log=/tmp/log]", "Started.\n[Historical command record: fx no longer owns or controls this process; recorded url=http://localhost/]"}
	if len(d.History) != len(want) {
		t.Fatal(d.History)
	}
	for i, turn := range d.History {
		if turn.Kind != "assistant" || turn.Assistant == nil || *turn.Assistant != want[i] {
			t.Fatal(turn)
		}
	}
}

func TestInlineCompactionHistoryAndContext(t *testing.T) {
	root, repo := t.TempDir(), t.TempDir()
	id := "inline-cuts"
	dir := filepath.Join(root, "sessions", id)
	requireOK(t, os.MkdirAll(dir, 0700))
	type obj = map[string]any
	cut := func(summary string, n int) obj {
		return obj{"kind": "compacted_summary", "summary": summary, "removed_turn_count": n + 5, "compaction_count": n + 2, "root_user_messages": []string{"archived evidence"}, "permission_feedback_complete": false}
	}
	turn := func(prompt string) obj {
		return obj{"kind": "assistant", "user": obj{"text": prompt}, "assistant": "answer"}
	}
	history := []obj{cut("first handoff", 0), turn("covered prompt"), cut("second handoff", 1), turn("retained prompt")}
	data, err := json.Marshal(obj{"schema_version": 2, "created_at_ms": 1, "updated_at_ms": 2, "id": id, "workspace_root": repo, "history_len": len(history), "history": history})
	requireOK(t, err)
	requireOK(t, os.WriteFile(filepath.Join(dir, "session.json"), data, 0600))
	check := func(converted bool) {
		t.Helper()
		d, err := Inspect(root, repo, id, 0)
		requireOK(t, err)
		wantUpdated := int64(2)
		if converted {
			wantUpdated = 1
		}
		if d.Updated != wantUpdated {
			t.Fatalf("updated %d, want %d", d.Updated, wantUpdated)
		}
		if len(d.History) != 4 {
			t.Fatal(d.History)
		}
		for i, want := range []string{"first handoff", "second handoff"} {
			summary := d.History[i*2].CompactedSummary
			removed, count := i+5, i+2
			if converted {
				removed, count = i, i+1
			}
			if summary == nil || summary.Summary != want || summary.Removed != removed || summary.Compactions != count {
				t.Fatal(summary)
			}
		}
	}
	check(false)
	s, err := OpenStoredID(root, repo, id)
	requireOK(t, err)
	requireOK(t, s.Close())
	requireOK(t, os.RemoveAll(dir))
	check(true)
	s, err = OpenStoredID(root, repo, id)
	requireOK(t, err)
	defer s.Close()
	messages := s.ContextMessages()
	if len(messages) != 3 || !strings.Contains(messages[0].Content, "second handoff") || messages[1].Content != "retained prompt" || messages[2].Content != "answer" {
		t.Fatal(messages)
	}
}

func TestInlineSummaryOnlySession(t *testing.T) {
	root, repo := t.TempDir(), t.TempDir()
	const id = "summary-only"
	dir := filepath.Join(root, "sessions", id)
	requireOK(t, os.MkdirAll(dir, 0700))
	type obj = map[string]any
	cut := obj{"kind": "compacted_summary", "summary": "legacy", "removed_turn_count": 2, "compaction_count": 1}
	save := func() {
		t.Helper()
		data, err := json.Marshal(obj{"schema_version": 1, "id": id, "workspace_root": repo, "conversation_language": "en", "created_at_ms": 1, "updated_at_ms": 2, "history_len": 1, "history": []obj{cut}})
		requireOK(t, err)
		requireOK(t, os.WriteFile(filepath.Join(dir, "session.json"), data, 0600))
	}
	cut["summary"] = obj{"encoding": "base64", "data": "/w=="}
	save()
	if _, err := OpenStoredID(root, repo, id); !errors.Is(err, ErrInvalidSessionFormat) {
		t.Fatal(err)
	}
	if _, err := openSnapshot(root, repo, id); !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	cut["summary"] = "legacy"
	save()
	s, err := OpenStoredID(root, repo, id)
	requireOK(t, err)
	requireOK(t, s.Close())
	requireOK(t, os.RemoveAll(dir))
	row, err := LatestSummary(root, repo)
	requireOK(t, err)
	if row.ID != id || row.Turns != 1 {
		t.Fatal(row)
	}
	s, err = OpenStoredID(root, repo, id)
	requireOK(t, err)
	defer s.Close()
	m := s.ContextMessages()
	if len(m) != 1 || !strings.Contains(m[0].Content, "legacy") {
		t.Fatal(m)
	}
}

func TestInspectAndListLegacyFrames(t *testing.T) {
	const id = "IerT7Kltrcr8"
	for _, tc := range []struct {
		name, from, to, title, issue string
	}{
		{"default schema", `"schema_version":3,`, "", "CONV_FIRST", ""},
		{"missing timestamp", `"timestamp_ms"`, `"other"`, "Untitled session", "line 2 is not a valid event"},
		{"out of order", `"seq":2`, `"seq":5`, "CONV_FIRST", "line 2 is out of order"},
		{"unknown event", `"assistant":`, `"other":`, "Untitled session", "line 2 is not a valid event"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, repo := t.TempDir(), testutil.Workspace(t)
			requireOK(t, os.CopyFS(root, os.DirFS("../../testdata/legacy-session")))
			path := filepath.Join(root, "sessions", id, "events.jsonl")
			data, err := os.ReadFile(path)
			requireOK(t, err)
			lines := strings.Split(string(data), "\n")
			lines[1] = strings.Replace(lines[1], tc.from, tc.to, 1)
			requireOK(t, os.WriteFile(path, []byte(strings.Join(lines, "\n")), 0600))
			page, err := SavedPage(root, repo, true, 10, "")
			requireOK(t, err)
			if len(page.Sessions) != 1 || page.Sessions[0].Title != tc.title {
				t.Fatal(page)
			}
			detail, err := Inspect(root, repo, id, 0)
			if tc.issue != "" {
				if err == nil || !strings.Contains(err.Error(), tc.issue) {
					t.Fatalf("inspect returned %v, want %s", err, tc.issue)
				}
			} else if err != nil || len(detail.History) != 2 {
				t.Fatalf("inspect returned %d turns, %v", len(detail.History), err)
			}
		})
	}
}

func TestMigrateLegacyCommandRules(t *testing.T) {
	identity := func(backend, provenance string) permissionBytes {
		var data []byte
		for _, field := range []string{"fx-permission-state-v1", "go test", "/repo", "foreground", backend, "linux", provenance} {
			data = binary.BigEndian.AppendUint64(data, uint64(len(field)))
			data = append(data, field...)
		}
		return permissionBytes(data)
	}
	rules := []savedPermissionRule{
		{1, "command", identity("none", "a"), "allowed", "allow", 1},
		{2, "command", identity("sandbox", "b"), "denied", "deny", 2},
		{3, "command", identity("none", "c"), "latest denial", "deny", 3},
		{4, "command", identity("sandbox", "d"), "limited allow", "allow", 4},
	}
	path := filepath.Join(t.TempDir(), "permissions.json")
	load := func(rules []savedPermissionRule) *savedPermissionState {
		data, err := json.Marshal(savedPermissionState{Version: 1, Next: 5, Rules: rules})
		requireOK(t, err)
		requireOK(t, os.WriteFile(path, data, 0600))
		p, err := readSavedPermissions(path)
		requireOK(t, err)
		return p
	}
	p := load(rules)
	if p.Version != 2 || p.Next != 5 || len(p.Rules) != 1 {
		t.Fatal(p)
	}
	r := p.Rules[0]
	if r.ID != 2 || r.Generation != 3 || r.Decision != "deny" || r.Display != "latest denial" || !strings.Contains(string(r.Canonical), "fx-permission-state-v2") {
		t.Fatal(r)
	}
	if got := load(rules[3:]); len(got.Rules) != 0 || got.Next != 5 {
		t.Fatal(got)
	}
}

func TestResumePickerPagesLegacyCheckpointWithoutCountingATurn(t *testing.T) {
	root, repo := t.TempDir(), testutil.Workspace(t)
	template, err := os.ReadFile("../../testdata/legacy-session/sessions/IerT7Kltrcr8/session.json")
	requireOK(t, err)
	for _, id := range []string{"empty", "checkpoint", "broken"} {
		dir := filepath.Join(root, "sessions", id)
		requireOK(t, os.MkdirAll(dir, 0700))
		var meta map[string]any
		requireOK(t, json.Unmarshal(template, &meta))
		meta["id"], meta["workspace_root"], meta["origin_workspace_root"] = id, repo, repo
		data, err := json.Marshal(meta)
		requireOK(t, err)
		if id == "broken" {
			data = []byte("{")
		}
		requireOK(t, os.WriteFile(filepath.Join(dir, "session.json"), data, 0600))
		var events string
		if id == "checkpoint" {
			events = `{"schema_version":3,"seq":1,"timestamp_ms":1,"event":{"context_checkpoint":{"covers_through_seq":0,"summary":"saved context"}}}` + "\n"
		}
		requireOK(t, os.WriteFile(filepath.Join(dir, "events.jsonl"), []byte(events), 0600))
	}
	rows, err := AllSummaries(root, repo)
	requireOK(t, err)
	if len(rows) != 1 || rows[0].ID != "checkpoint" || rows[0].Turns != 0 {
		t.Fatalf("resume picker rows: %+v", rows)
	}
	page, err := SavedPage(root, repo, true, 10, "")
	requireOK(t, err)
	if page.Count != 3 {
		t.Fatalf("full catalog: %+v", page)
	}
}

func TestPendingUpgradeListsStableSnapshotWithoutOpening(t *testing.T) {
	for _, name := range []string{"session.json", "session.legacy.json"} {
		t.Run(name, func(t *testing.T) {
			root, repo := t.TempDir(), testutil.Workspace(t)
			const id = "legacy-pending"
			dir := filepath.Join(root, "sessions", id)
			requireOK(t, os.MkdirAll(dir, 0700))
			write := func(name string, data []byte) {
				t.Helper()
				requireOK(t, os.WriteFile(filepath.Join(dir, name), data, 0600))
			}
			data, err := json.Marshal(map[string]any{"schema_version": 2, "id": id, "workspace_root": repo, "conversation_language": "en", "created_at_ms": 1, "updated_at_ms": 2, "history_len": 1, "history": []any{map[string]string{"user": "question", "assistant": "answer"}}})
			requireOK(t, err)
			write(name, data)
			write("authority.pending.json", []byte("{}"))
			rows, err := PickerSummaries(context.Background(), root, repo, nil)
			requireOK(t, err)
			if len(rows) != 1 || rows[0].ID != id || rows[0].Turns != 1 {
				t.Fatalf("picker: %+v", rows)
			}
			report, err := DiagnoseSessions(context.Background(), root, repo, true)
			requireOK(t, err)
			if name == "session.legacy.json" {
				if len(report.Problems) != 0 || report.Convertible != 0 {
					t.Fatalf("doctor: %+v", report)
				}
				conversion, err := ConvertLegacySessions(root)
				requireOK(t, err)
				if conversion.Converted != 0 || len(conversion.Skipped) != 0 {
					t.Fatalf("conversion: %+v", conversion)
				}
			} else if len(report.Problems) != 1 || report.Problems[0].Reason != ErrSessionUpdating.Error() {
				t.Fatalf("doctor: %+v", report.Problems)
			}
			if name == "session.legacy.json" {
				write("session.json", []byte("{"))
				rows, err = PickerSummaries(context.Background(), root, repo, nil)
				requireOK(t, err)
				if len(rows) != 1 || rows[0].ID != id {
					t.Fatal(rows)
				}
			}
			want := "session.json can't be read in any format this fx knows (SessionAuthorityBoundaryUnavailable)"
			if name == "session.legacy.json" {
				want = "session.json is not valid JSON"
			}
			conversion, err := ConvertLegacySessions(root)
			requireOK(t, err)
			if conversion.Converted != 0 || len(conversion.Skipped) != 1 || conversion.Skipped[0].Reason != want {
				t.Fatalf("pending conversion: %+v", conversion)
			}
			if _, err := OpenStoredID(root, repo, id); !errors.Is(err, ErrSessionUpdating) {
				t.Fatal(err)
			}
			if _, err := openSnapshot(root, repo, id); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("published pending snapshot", err)
			}
			write("authority.json", []byte("{}"))
			rows, err = PickerSummaries(context.Background(), root, repo, nil)
			requireOK(t, err)
			if len(rows) != 0 {
				t.Fatalf("listed superseded snapshot: %+v", rows)
			}
		})
	}
}

func TestOrphanPendingUpgradeLeavesUnidentifiedDataAlone(t *testing.T) {
	root, repo := t.TempDir(), testutil.Workspace(t)
	base := filepath.Join(root, "sessions")
	dir := filepath.Join(base, "pending-authority")
	requireOK(t, os.MkdirAll(dir, 0700))
	files := map[string]string{"authority.pending.json": "pending", "events.jsonl": "unidentified saved data\n"}
	for _, name := range []string{"", "session.legacy.json"} {
		if name != "" {
			files[name] = "{"
		}
		for file, contents := range files {
			requireOK(t, os.WriteFile(filepath.Join(dir, file), []byte(contents), 0600))
		}
		rows, err := readLegacyCatalog(context.Background(), base, nil)
		requireOK(t, err)
		if len(rows) != 0 {
			t.Fatalf("phantom session: %+v", rows)
		}
		report, err := DiagnoseSessions(context.Background(), root, repo, true)
		requireOK(t, err)
		if len(report.Problems) != 0 || report.Convertible != 0 {
			t.Fatal(report)
		}
		conversion, err := ConvertLegacySessions(root)
		requireOK(t, err)
		if conversion.Converted != 0 || len(conversion.Skipped) != 0 {
			t.Fatal(conversion)
		}
		for file, want := range files {
			got, err := os.ReadFile(filepath.Join(dir, file))
			requireOK(t, err)
			if string(got) != want {
				t.Fatalf("changed %s", file)
			}
		}
	}
}

// Port of session-recovery.test.ts's latest-resume case.
func TestResumeLatestLegacyWithUnrelatedPendingAuthority(t *testing.T) {
	root, repo := t.TempDir(), testutil.Workspace(t)
	base := filepath.Join(root, "sessions")
	orphan := filepath.Join(base, "pending-authority")
	requireOK(t, os.MkdirAll(orphan, 0700))
	files := map[string]string{"authority.pending.json": "pending", "events.jsonl": "unidentified saved data\n"}
	for name, data := range files {
		requireOK(t, os.WriteFile(filepath.Join(orphan, name), []byte(data), 0600))
	}
	ids := []string{"legacy000003", "legacy000001", "legacy000002"}
	for i, id := range ids {
		dir := filepath.Join(base, id)
		requireOK(t, os.CopyFS(dir, os.DirFS("../../testdata/legacy-session/sessions/IerT7Kltrcr8")))
		path := filepath.Join(dir, "session.json")
		raw, err := os.ReadFile(path)
		requireOK(t, err)
		var meta map[string]any
		requireOK(t, json.Unmarshal(raw, &meta))
		meta["id"], meta["workspace_root"], meta["origin_workspace_root"] = id, repo, repo
		meta["updated_at_ms"] = int64(1900000000000) + int64(i)
		raw, err = json.Marshal(meta)
		requireOK(t, err)
		requireOK(t, os.WriteFile(path, raw, 0600))
	}
	s, err := Open(root, repo, true)
	requireOK(t, err)
	requireOK(t, s.Close())
	if s.ID() != ids[2] {
		t.Fatalf("resumed %s", s.ID())
	}
	for name, want := range files {
		got, err := os.ReadFile(filepath.Join(orphan, name))
		requireOK(t, err)
		if string(got) != want {
			t.Fatalf("changed %s", name)
		}
	}
}
