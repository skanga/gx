package testutil

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

// CopyLegacySession seeds the recorded fx turns and gives the fixture a
// workspace absolute on this host. Permission records keep their original keys.
func CopyLegacySession(t *testing.T, store, workspace string) string {
	t.Helper()
	const id = "IerT7Kltrcr8"
	if err := os.CopyFS(store, os.DirFS("../../testdata/legacy-session")); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(store, "sessions", id, "session.json")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var header map[string]json.RawMessage
	if err := json.Unmarshal(raw, &header); err != nil {
		t.Fatal(err)
	}
	root, err := json.Marshal(workspace)
	if err != nil {
		t.Fatal(err)
	}
	header["origin_workspace_root"], header["workspace_root"] = root, root
	raw, err = json.Marshal(header)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	return id
}
