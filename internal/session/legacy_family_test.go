package session

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"gx/internal/filelock"
	"gx/internal/model"
)

func TestResumeLegacyFamily(t *testing.T) {
	root, repo := t.TempDir(), t.TempDir()
	const parent, child, missing = "LegacyParent", "LegacyHelper", "MissingChild"
	base := filepath.Join(root, "sessions")
	save := func(path string, v any) {
		t.Helper()
		raw, err := json.Marshal(v)
		requireOK(t, err)
		requireOK(t, os.WriteFile(path, raw, 0600))
	}
	for _, id := range []string{parent, child} {
		dir := filepath.Join(base, id)
		requireOK(t, os.MkdirAll(dir, 0700))
		h := legacyFixtureHeader(id, repo)
		h.Child = id == child
		h.Model, h.Effort = "saved", "low"
		save(filepath.Join(dir, "session.json"), h)
		data := `{"schema_version":3,"seq":1,"timestamp_ms":10,"event":{"user":{"text":"review the change","images":[]}}}
{"schema_version":3,"seq":2,"timestamp_ms":11,"event":{"assistant":{"text":"review complete"}}}
{"schema_version":3,"seq":3,"timestamp_ms":12,"event":{"turn_completed":{"files":[]}}}
`
		requireOK(t, os.WriteFile(filepath.Join(dir, "events.jsonl"), []byte(data), 0600))
	}
	registry := filepath.Join(base, parent, "subagent")
	requireOK(t, os.MkdirAll(registry, 0700))
	owner := filepath.Join(base, child, "subagent")
	requireOK(t, os.MkdirAll(owner, 0700))
	save(filepath.Join(owner, "owner.json"), map[string]any{"schema_version": 1, "parent_id": parent})
	entry := func(name, id string) map[string]any {
		return map[string]any{"id": id, "kind": "persistent", "persistent": map[string]string{"agent": name, "instructions": "Inspect changes."}, "phase": "idle", "work_generation": 1, "active": nil, "last_work_id": "saved-work", "last_request_fingerprint": nil, "last_outcome": "completed", "last_failure": nil}
	}
	save(filepath.Join(registry, "children.json"), map[string]any{"schema_version": 2, "parent_id": parent, "generation": 2, "children": []any{entry("lost", missing), entry("helper", child)}})
	if _, err := Inspect(root, repo, parent+"/helper", 1); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("unconverted child should be hidden", err)
	}
	lock, err := filelock.Try(filepath.Join(base, child, "session.lock"))
	requireOK(t, err)
	_, err = OpenStoredID(root, repo, parent)
	requireOK(t, lock.Close())
	if !errors.Is(err, filelock.ErrBusy) {
		t.Fatal("expected busy child", err)
	}
	if _, err := readSnapshot(root, repo, parent); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("partially published family", err)
	}
	s, err := OpenStoredID(root, repo, parent)
	requireOK(t, err)
	requireOK(t, s.Close())
	d, err := Inspect(root, repo, parent+"/helper", 1)
	requireOK(t, err)
	if d.ID != child || len(d.History) != 1 || *d.History[0].Assistant != "review complete" {
		t.Fatal(d)
	}
	lock, err = filelock.Try(filepath.Join(base, child, "session.lock"))
	requireOK(t, err)
	held, err := ConvertLegacySessions(root)
	requireOK(t, lock.Close())
	requireOK(t, err)
	if len(held.Kept) != 1 || held.Kept[0].ID != child {
		t.Fatal(held)
	}
	if _, err := os.Stat(filepath.Join(base, parent)); !os.IsNotExist(err) {
		t.Fatal("verified parent should be cleaned", err)
	}
	if _, err := os.Stat(filepath.Join(base, child)); err != nil {
		t.Fatal("busy child should be kept", err)
	}
	report, err := ConvertLegacySessions(root)
	requireOK(t, err)
	if report.Converted != 0 || len(report.Skipped) != 0 || len(report.Kept) != 0 {
		t.Fatal(report)
	}
	for _, id := range []string{parent, child} {
		if _, err := os.Stat(filepath.Join(base, id)); !os.IsNotExist(err) {
			t.Fatalf("uncleaned member %s: %v", id, err)
		}
	}
	s, err = OpenStoredID(root, repo, parent)
	requireOK(t, err)
	defer s.Close()
	for _, name := range s.OpenChildNames() {
		c, err := s.OpenChild(name)
		requireOK(t, err)
		switch name {
		case "helper":
			if c.ID() != child || c.CurrentChildWork().Outcome != "completed" || c.CurrentChildWork().Instructions != "Inspect changes." || c.AgentProfile().Model != "saved" {
				t.Fatal(c.ID(), c.CurrentChildWork(), c.AgentProfile())
			}
			requireOK(t, c.Append(model.Message{Role: "user", Content: "Continue reviewing."}))
		case "lost":
			if c.ID() != missing || c.CurrentChildWork().Outcome != "lost" {
				t.Fatal(c.ID(), c.CurrentChildWork())
			}
		default:
			t.Fatal(name)
		}
		requireOK(t, c.Close())
	}
	if len(s.OpenChildNames()) != 2 {
		t.Fatal(s.OpenChildNames())
	}
}
