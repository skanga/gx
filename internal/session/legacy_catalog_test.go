package session

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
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
	if _, err = OpenStoredID(root, repo, id); err == nil || !strings.Contains(err.Error(), "permission rules") {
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
