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
