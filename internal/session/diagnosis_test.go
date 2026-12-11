package session

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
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
