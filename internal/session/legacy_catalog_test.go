package session

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLegacyCatalogPagination(t *testing.T) {
	root, repo := t.TempDir(), t.TempDir()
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

func TestLegacyResumeRefusesUnsupportedRulesBeforePublishing(t *testing.T) {
	root, repo := t.TempDir(), t.TempDir()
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
