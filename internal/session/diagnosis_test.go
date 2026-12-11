package session

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestDoctorLegacyRecoveryAdvice(t *testing.T) {
	const id = "LegacyParent"
	const events = `{"schema_version":3,"seq":1,"timestamp_ms":1,"event":{"user":{"text":"hello","images":[]}}}
{"schema_version":3,"seq":2,"timestamp_ms":2,"event":{"assistant":{"text":"done"}}}
{"schema_version":3,"seq":3,"timestamp_ms":3,"event":{"turn_completed":{"files":[]}}}
`
	for _, tc := range []struct {
		name, journal                     string
		badRules, goodTurns, withoutRules bool
	}{
		{"complete", events, false, false, false},
		{"missing", "", false, false, false},
		{"first frame", "bad\n", false, false, false},
		{"good prefix", events + "bad\n", false, true, false},
		{"permission rules", events, true, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo, storage := t.TempDir(), t.TempDir()
			dir := filepath.Join(storage, "sessions", id)
			requireOK(t, os.MkdirAll(dir, 0700))
			h, err := json.Marshal(legacyFixtureHeader(id, repo))
			requireOK(t, err)
			requireOK(t, os.WriteFile(filepath.Join(dir, "session.json"), h, 0600))
			if tc.journal != "" {
				requireOK(t, os.WriteFile(filepath.Join(dir, "events.jsonl"), []byte(tc.journal), 0600))
			}
			if tc.badRules {
				requireOK(t, os.WriteFile(filepath.Join(dir, "permissions.json"), []byte("{"), 0600))
			}
			d, err := DiagnoseSessions(context.Background(), storage, t.TempDir(), false)
			requireOK(t, err)
			if len(d.Saved.Sessions) != 0 {
				t.Fatalf("legacy root counted as converted: %v", d)
			}
			if _, err := os.Lstat(filepath.Join(dir, "session.lock")); !os.IsNotExist(err) {
				t.Fatalf("diagnostics created a lock: %v", err)
			}
			if tc.name == "complete" || tc.name == "missing" {
				if d.Convertible != 1 || len(d.Problems) != 0 {
					t.Fatal(d)
				}
			} else if d.Convertible != 0 || len(d.Problems) != 1 || d.Problems[0].GoodTurns != tc.goodTurns || d.Problems[0].WithoutRules != tc.withoutRules {
				t.Fatal(d)
			}
			if tc.name == "missing" {
				_, err := recoverLegacy(storage, id)
				if !errors.Is(err, ErrRecoveryNotNeeded) {
					t.Fatal(err)
				}
				s, err := OpenStoredID(storage, repo, id)
				requireOK(t, err)
				requireOK(t, s.Close())
			}
			if tc.goodTurns || tc.withoutRules {
				recovered, err := recoverLegacy(storage, id)
				requireOK(t, err)
				if recovered.PermissionRulesDropped != tc.withoutRules || recovered.Turns != 1 {
					t.Fatal(recovered)
				}
			}
		})
	}
}

func TestDoctorFXBlobChecks(t *testing.T) {
	const id, digest = "LegacyParent", "44136fa355b3678a1146ad16f7e8649e94fb4fc21fe77e8310c060f61caaff8a"
	profile := t.TempDir()
	fxFamilyFixture(t, profile, t.TempDir())(id, "root", "", `"kind":"set","key":"moved_files","value":{"map":"`+digest+`"},"blobs":["`+digest+`"]`)
	dir := filepath.Join(profile, "sessions", "v2", id)
	requireOK(t, os.Mkdir(filepath.Join(dir, "blobs"), 0700))
	for _, tc := range []struct {
		data             string
		badFast, badDeep bool
	}{
		{"", true, true}, {"{}", false, false}, {"no", false, true},
	} {
		if tc.data != "" {
			requireOK(t, os.WriteFile(filepath.Join(dir, "blobs", digest), []byte(tc.data), 0600))
		}
		for _, deep := range []bool{false, true} {
			want := tc.badFast || deep && tc.badDeep
			if err := checkFXJournal(context.Background(), dir, id, deep); (err != nil) != want {
				t.Fatalf("data %q deep %t: %v", tc.data, deep, err)
			}
		}
	}
}

func TestDoctorSnapshotMatchesJournalPrefix(t *testing.T) {
	const id = "SnapshotRoot"
	root, repo := t.TempDir(), t.TempDir()
	dir := filepath.Join(root, "sessions", "v2", id)
	writer := fxFamilyFixture(t, root, repo)
	records := []string{
		`"kind":"turn_started","turn":1`,
		`"kind":"turn_interrupted","turn":1,"reason":"cancel"`,
		`"kind":"child_spawned","child":"kid","work_id":"one","data":{"agent":"helper"}`,
		`"kind":"child_finished","child":"kid","work_id":"one","outcome":"ok","data":{"note":"done"}`,
		`"kind":"child_spawned","child":"kid","work_id":"two"`,
		`"kind":"child_finished","child":"kid","work_id":"one","outcome":"failed"`,
		`"kind":"set","key":"client_prompt","value":null`,
	}
	writer(id, "root", "", records...)
	info, err := os.Stat(filepath.Join(dir, "log.jsonl"))
	requireOK(t, err)
	records = append(records, `"kind":"compacted","data":{}`, `"kind":"turn_started","turn":2`)
	child := map[string]any{"id": "kid", "work_id": "two", "open": true, "seq": 7, "outcome": "ok", "finish_data": map[string]string{"note": "done"}}
	base := map[string]any{"children": []any{child}, "prefs": json.RawMessage(`{"model":"openai/gpt-5","effort":"auto","fast_mode":false}`), "client_prompt": nil, "last_turn": 2, "open_turn": 2, "committed": 0, "interrupted": 1, "last_interrupted": map[string]any{"turn": 1, "reason": "cancel"}, "last_compaction_seq": 10, "compaction_offset": info.Size()}
	for _, tc := range []struct {
		name string
		edit func(map[string]any)
	}{
		{"valid", nil},
		{"compaction points at another byte", func(s map[string]any) { s["compaction_offset"] = info.Size() + 1 }},
		{"missing explicit null", func(s map[string]any) { delete(s, "client_prompt") }},
		{"forged child", func(s map[string]any) { s["children"] = []any{} }},
		{"wrong open turn", func(s map[string]any) { s["open_turn"] = 1 }},
		{"missing counter", func(s map[string]any) { delete(s, "committed") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := maps.Clone(base)
			if tc.edit != nil {
				tc.edit(s)
			}
			raw, err := json.Marshal(s)
			requireOK(t, err)
			writer(id, "root", "", append(slices.Clone(records), `"kind":"snapshot","covers_seq":11,"state":`+string(raw))...)
			for _, deep := range []bool{false, true} {
				err := checkFXJournal(context.Background(), dir, id, deep)
				if (err != nil) != (tc.edit != nil) {
					t.Fatalf("deep %t: %v", deep, err)
				}
			}
		})
	}
}

func TestDoctorSnapshotOfFork(t *testing.T) {
	const id = "SnapshotFork"
	root, repo := t.TempDir(), t.TempDir()
	write := fxFamilyFixture(t, root, repo)
	const spawn = `"kind":"child_spawned","child":"inherited","work_id":"work"`
	const child = `{"id":"inherited","work_id":"work","open":true,"seq":3}`
	snapshot := func(seq, children string) string {
		return `"kind":"snapshot","covers_seq":` + seq + `,"state":{"children":[` + children + `],"last_turn":0,"committed":0,"interrupted":0,"prefs":{"model":"openai/gpt-5","effort":"auto","fast_mode":false}}`
	}
	for _, tc := range []struct {
		name, inherited, local string
		valid                  bool
	}{
		{"fork drops inherited child", child, "", true},
		{"malformed inherited child", `{"open":true}`, "", false},
		{"child leaked into fork", child, child, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			write(id, "root", `,"forked_from":{"id":"source","seq":4}`, spawn, snapshot("3", tc.inherited), snapshot("4", tc.local))
			dir := filepath.Join(root, "sessions", "v2", id)
			err := checkFXJournal(context.Background(), dir, id, false)
			if (err == nil) != tc.valid {
				t.Fatalf("valid %t: %v", tc.valid, err)
			}
		})
	}
}

func TestDoctorFXEventBodies(t *testing.T) {
	const id = "QueueRoot"
	for _, tc := range []struct {
		name, record string
		damaged      bool
	}{
		{"queued text", `"kind":"input_accepted","id":18446744073709551615,"text":"","images":null`, false},
		{"missing text", `"kind":"input_accepted","id":1`, true},
		{"negative id", `"kind":"input_accepted","id":-1,"text":"hi"`, true},
		{"incomplete image", `"kind":"input_accepted","id":2,"text":"hi","images":[{"id":1}]`, true},
		{"image", `"kind":"input_accepted","id":1,"text":"","images":[{"id":1,"path":"p","snapshot_path":"s","snapshot_sha256":"h","media_type":"image/png"}]`, false},
		{"settled input", `"kind":"input_delivered","id":0,"blobs":["ignored"]`, false},
		{"missing withdrawal id", `"kind":"input_withdrawn"`, true},
		{"null delivery id", `"kind":"input_delivered","id":null`, true},
		{"future event", `"kind":"future_event","blobs":{},"text":false`, false},
		{"missing turn", `"kind":"turn_started"`, true},
		{"unknown interruption", `"kind":"turn_interrupted","turn":2,"reason":"other"`, true},
		{"null item data", `"kind":"item","turn":1,"type":"future","data":null`, false},
		{"missing item data", `"kind":"item","turn":1,"type":"future"`, true},
		{"missing work id", `"kind":"child_spawned","child":"X"`, true},
		{"invalid outcome", `"kind":"child_finished","child":"X","work_id":"w","outcome":"other"`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			fxFamilyFixture(t, root, t.TempDir())(id, "root", "", tc.record)
			for _, deep := range []bool{false, true} {
				err := checkFXJournal(context.Background(), filepath.Join(root, "sessions", "v2", id), id, deep)
				if (err != nil) != tc.damaged {
					t.Fatalf("deep %t: %v", deep, err)
				}
			}
		})
	}
}
