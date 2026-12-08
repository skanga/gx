package session

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gx/internal/filelock"
)

func TestConvertLegacySessions(t *testing.T) {
	root, repo := t.TempDir(), t.TempDir()
	const good, busy, bad, orphan = "LegacySaved1", "LegacyBusy01", "LegacyBad001", "LegacyOrphan"
	for _, id := range []string{good, busy, bad, orphan} {
		dir := filepath.Join(root, "sessions", id)
		requireOK(t, os.MkdirAll(dir, 0700))
		data, err := json.Marshal(legacyHeader{Version: 4, ID: id, Origin: repo, Workspace: repo, Child: id == orphan})
		requireOK(t, err)
		if id == bad {
			data = []byte("{}")
		}
		requireOK(t, os.WriteFile(filepath.Join(dir, "session.json"), data, 0600))
		journal := `{"schema_version":3,"seq":1,"timestamp_ms":10,"event":{"user":{"text":"resume me","images":[]}}}
{"schema_version":3,"seq":2,"timestamp_ms":11,"event":{"assistant":{"text":"ready"}}}
{"schema_version":3,"seq":3,"timestamp_ms":12,"event":{"turn_completed":{"files":[]}}}
`
		requireOK(t, os.WriteFile(filepath.Join(dir, "events.jsonl"), []byte(journal), 0600))
	}
	terminal := filepath.Join(root, "sessions", good, "terminal")
	deep := filepath.Join(terminal, filepath.FromSlash(strings.Repeat("a/", 8)))
	requireOK(t, os.MkdirAll(deep, 0700))
	lock, err := filelock.Try(filepath.Join(root, "sessions", busy, "session.lock"))
	requireOK(t, err)
	report, err := ConvertLegacySessions(root)
	requireOK(t, lock.Close())
	requireOK(t, err)
	if report.Converted != 1 || report.Busy != 1 || report.Unreadable != 1 || len(report.Skipped) != 2 || len(report.Kept) != 1 || report.Kept[0].ID != orphan || len(report.LeftOut) != 1 || report.LeftOut[0].Cause != "too_deep" || report.LeftOut[0].Member != good {
		t.Fatalf("%+v", report)
	}
	requireOK(t, os.RemoveAll(filepath.Join(root, "sessions", good)))
	state, err := readSnapshot(root, repo, good)
	requireOK(t, err)
	if len(state.Messages) != 2 || state.Messages[0].Content != "resume me" || state.Messages[1].Content != "ready" {
		t.Fatal(state.Messages)
	}
	report, err = ConvertLegacySessions(root)
	requireOK(t, err)
	if report.Converted != 1 || report.Busy != 0 || report.Unreadable != 1 {
		t.Fatal(report)
	}
	report, err = ConvertLegacySessions(root)
	requireOK(t, err)
	if report.Converted != 0 || report.Unreadable != 1 {
		t.Fatal(report)
	}
}
