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
	header, err := json.Marshal(map[string]any{"schema_version": 4, "created_at_ms": 1, "updated_at_ms": 2, "id": id, "origin_workspace_root": repo, "workspace_root": repo, "model": "fixture", "conversation_language": "und-Latn"})
	requireOK(t, err)
	requireOK(t, os.WriteFile(filepath.Join(dir, "session.json"), header, 0600))
	requireOK(t, os.WriteFile(filepath.Join(dir, "events.jsonl"), nil, 0600))
	requireOK(t, os.WriteFile(filepath.Join(client, "system-prompt.txt"), []byte("Use the editor context."), 0600))
	requireOK(t, os.WriteFile(filepath.Join(client, "mcp-tool-identities.json"), []byte(`{"mcp_mini_browser_read":{"title":"Read page", "tool":"browser_read","server":"mini"}}`), 0600))
	s, err := OpenStoredID(home, repo, id)
	requireOK(t, err)
	requireOK(t, s.Close())
	report, err := ConvertLegacySessions(home)
	requireOK(t, err)
	if report.Converted != 0 || len(report.Skipped) != 0 {
		t.Fatal(report)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("verified client source still present: %v", err)
	}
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

func TestLegacyClientKeepsUnrepresentedSource(t *testing.T) {
	for _, raw := range []string{
		`{"read":{"server":"mini","tool":"read","title":" Read page "}}`,
		`{"read":{"server":"mini","tool":"read","future":true}}`,
		`{"read":{"server":"other","server":"mini","tool":"read"}}`,
		`{"read":{"server":"other","tool":"read"},"read":{"server":"mini","tool":"read"}}`,
	} {
		dir := t.TempDir()
		client := filepath.Join(dir, "client")
		requireOK(t, os.Mkdir(client, 0700))
		requireOK(t, os.WriteFile(filepath.Join(client, "mcp-tool-identities.json"), []byte(raw), 0600))
		var state snapshot
		requireOK(t, restoreLegacyClient(client, &state))
		if len(state.ToolIdentities) != 1 {
			t.Fatalf("expected display identity from %s", raw)
		}
		source := inspectLegacyCleanupSource(dir)
		if source.savedSideFiles(dir, filepath.Dir(filepath.Dir(dir)), "", &state) {
			t.Fatalf("cleanup accepted a lossy import of %s", raw)
		}
	}
}
