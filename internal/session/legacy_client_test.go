package session

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestLegacyClientSideFilesSurviveResume(t *testing.T) {
	home, repo := t.TempDir(), t.TempDir()
	const id = "LegacyClient"
	dir := filepath.Join(home, "sessions", id)
	client := filepath.Join(dir, "client")
	requireOK(t, os.MkdirAll(client, 0700))
	header, err := json.Marshal(map[string]any{"schema_version": 4, "id": id, "origin_workspace_root": repo, "workspace_root": repo, "model": "fixture", "conversation_language": "und-Latn"})
	requireOK(t, err)
	requireOK(t, os.WriteFile(filepath.Join(dir, "session.json"), header, 0600))
	requireOK(t, os.WriteFile(filepath.Join(dir, "events.jsonl"), nil, 0600))
	requireOK(t, os.WriteFile(filepath.Join(client, "system-prompt.txt"), []byte("Use the editor context."), 0600))
	requireOK(t, os.WriteFile(filepath.Join(client, "mcp-tool-identities.json"), []byte(`{"mcp_mini_browser_read":{"server":"mini","tool":"browser_read","title":"Read page"}}`), 0600))
	s, err := OpenStoredID(home, repo, id)
	requireOK(t, err)
	requireOK(t, s.Close())
	requireOK(t, os.RemoveAll(dir))
	s, err = OpenStoredID(home, repo, id)
	requireOK(t, err)
	defer s.Close()
	if s.ClientPrompt() != "Use the editor context." {
		t.Fatalf("restored client prompt %q", s.ClientPrompt())
	}
	got, ok := s.MCPToolIdentity("mcp_mini_browser_read")
	if !ok || got != (MCPToolIdentity{Server: "mini", Tool: "browser_read", Title: "Read page"}) {
		t.Fatalf("restored tool identity %+v", got)
	}
}
