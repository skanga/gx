package session

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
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

func TestCleanupAfterEarlierImport(t *testing.T) {
	root, repo := t.TempDir(), t.TempDir()
	const id = "LegacyClean1"
	dir := filepath.Join(root, "sessions", id)
	requireOK(t, os.MkdirAll(dir, 0700))
	header, err := json.Marshal(legacyHeader{Version: 4, ID: id, Origin: repo, Workspace: repo})
	requireOK(t, err)
	requireOK(t, os.WriteFile(filepath.Join(dir, "session.json"), header, 0600))
	journal := filepath.Join(dir, "events.jsonl")
	requireOK(t, os.WriteFile(journal, nil, 0600))
	s, err := OpenStoredID(root, repo, id)
	requireOK(t, err)
	requireOK(t, s.Close())
	convert := func() {
		t.Helper()
		report, err := ConvertLegacySessions(root)
		requireOK(t, err)
		if report.Converted != 0 || len(report.Skipped) != 0 {
			t.Fatal(report)
		}
	}
	lock, err := filelock.Try(filepath.Join(dir, "session.lock"))
	requireOK(t, err)
	convert()
	_, err = os.Stat(journal)
	requireOK(t, err)
	requireOK(t, lock.Close())
	requireOK(t, os.WriteFile(journal, []byte("changed since import"), 0600))
	convert()
	data, err := os.ReadFile(journal)
	requireOK(t, err)
	if string(data) != "changed since import" {
		t.Fatal(string(data))
	}
	requireOK(t, os.WriteFile(journal, nil, 0600))
	headerPath := filepath.Join(dir, "session.json")
	requireOK(t, os.WriteFile(headerPath, []byte("{}"), 0600))
	convert()
	_, err = os.Stat(headerPath)
	requireOK(t, err)
	requireOK(t, os.WriteFile(headerPath, header, 0600))
	convert()
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatal("expected source cleanup", err)
	}
	s, err = OpenStoredID(root, repo, id)
	requireOK(t, err)
	requireOK(t, s.Close())
}

func TestCleanupVerifiesHostedTerminalCopy(t *testing.T) {
	home, repo := t.TempDir(), t.TempDir()
	const id = "TerminalRoot"
	dir := filepath.Join(home, "sessions", id)
	src := filepath.Join(dir, "terminal", "journal")
	dst := filepath.Join(home, "terminal", id, "terminal", "journal")
	requireOK(t, os.MkdirAll(filepath.Dir(src), 0700))
	header, err := json.Marshal(legacyHeader{Version: 4, ID: id, Origin: repo, Workspace: repo})
	requireOK(t, err)
	requireOK(t, os.WriteFile(filepath.Join(dir, "session.json"), header, 0600))
	requireOK(t, os.WriteFile(filepath.Join(dir, "events.jsonl"), nil, 0600))
	data := []byte{0, 1, 255}
	requireOK(t, os.WriteFile(src, data, 0600))
	s, err := OpenStoredID(home, repo, id)
	requireOK(t, err)
	requireOK(t, s.Close())
	requireOK(t, os.WriteFile(dst, []byte{0, 1, 0}, 0600))
	_, err = ConvertLegacySessions(home)
	requireOK(t, err)
	_, err = os.Stat(src)
	requireOK(t, err)
	requireOK(t, os.WriteFile(dst, data, 0600))
	_, err = ConvertLegacySessions(home)
	requireOK(t, err)
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatal("expected verified source to be removed", err)
	}
	got, err := os.ReadFile(dst)
	requireOK(t, err)
	if !bytes.Equal(got, data) {
		t.Fatalf("terminal archive contains %x", got)
	}
}

func TestConversionPreservesSourceWithInvalidTimestamps(t *testing.T) {
	for _, times := range [][2]int64{{-1, 2}, {5, 4}} {
		root, repo := t.TempDir(), t.TempDir()
		const id = "LegacyClock1"
		dir := filepath.Join(root, "sessions", id)
		requireOK(t, os.MkdirAll(dir, 0700))
		header, err := json.Marshal(legacyHeader{Version: 4, ID: id, Origin: repo, Workspace: repo, Created: times[0], Updated: times[1]})
		requireOK(t, err)
		path := filepath.Join(dir, "session.json")
		requireOK(t, os.WriteFile(path, header, 0600))
		requireOK(t, os.WriteFile(filepath.Join(dir, "events.jsonl"), nil, 0600))
		report, err := ConvertLegacySessions(root)
		requireOK(t, err)
		if report.Converted != 0 || report.Unreadable != 1 || len(report.Skipped) != 1 || report.Skipped[0].Reason != "session.json InvalidSessionMetadata" {
			t.Fatal(times, report)
		}
		after, err := os.ReadFile(path)
		requireOK(t, err)
		if !bytes.Equal(after, header) {
			t.Fatalf("conversion changed the source header for timestamps %v", times)
		}
	}
}

func TestLegacyTimestamp(t *testing.T) {
	for raw, want := range map[string]int64{
		`1792257546039`: 1792257546039, `"+01"`: 1, `"1__000"`: 1000,
		`"9223372036854775807.0"`: 9223372036854775807, `1.792257546039e12`: 1792257546039,
		`"0x1.0p4"`: 16, `"1e-99999999999999999999"`: 0,
	} {
		got, err := legacyTimestamp(json.RawMessage(raw))
		if err != nil || got != want {
			t.Errorf("%s: got %d, %v; want %d", raw, got, err, want)
		}
	}
	for _, raw := range []string{"", "null", "false", "1.5", `"1.0p1"`, `"0b1.0"`, `"9223372036854775808"`, `"1e99999999999999999999"`} {
		if _, err := legacyTimestamp(json.RawMessage(raw)); err != errInvalidLegacyMetadata {
			t.Errorf("%q: expected invalid metadata, got %v", raw, err)
		}
	}
}

func TestConvertedJournalActivity(t *testing.T) {
	root, repo := t.TempDir(), t.TempDir()
	const id = "LegacyClock2"
	dir := filepath.Join(root, "sessions", id)
	requireOK(t, os.MkdirAll(dir, 0700))
	header := `{"schema_version":4,"id":"LegacyClock2","created_at_ms":"1e2","updated_at_ms":"9_000","origin_workspace_root":` + strconv.Quote(repo) + `,"workspace_root":` + strconv.Quote(repo) + `}`
	requireOK(t, os.WriteFile(filepath.Join(dir, "session.json"), []byte(header), 0600))
	events := `{"schema_version":3,"seq":1,"timestamp_ms":301,"event":{"user":{"text":"read","images":[]}}}
{"schema_version":3,"seq":2,"timestamp_ms":300,"event":{"assistant":{"text":"done"}}}
{"schema_version":3,"seq":3,"timestamp_ms":300,"event":{"turn_completed":{"files":[]}}}
`
	requireOK(t, os.WriteFile(filepath.Join(dir, "events.jsonl"), []byte(events), 0600))
	report, err := ConvertLegacySessions(root)
	requireOK(t, err)
	if report.Converted != 1 {
		t.Fatal(report)
	}
	detail, err := Inspect(root, repo, id, 0)
	requireOK(t, err)
	if detail.Created != 100 || detail.Updated != 301 {
		t.Fatalf("converted timestamps = %d, %d", detail.Created, detail.Updated)
	}
}
