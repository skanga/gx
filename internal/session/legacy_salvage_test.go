package session

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"gx/internal/filelock"
)

func TestRecoverLegacyJournal(t *testing.T) {
	const id = "recover-source"
	const first = `{"schema_version":3,"seq":1,"timestamp_ms":100,"event":{"user":{"text":"first","images":[]}}}
{"schema_version":3,"seq":2,"timestamp_ms":101,"event":{"assistant":{"text":"kept"}}}
{"schema_version":3,"seq":3,"timestamp_ms":102,"event":{"turn_completed":{"files":[]}}}
`
	const second = `{"schema_version":3,"seq":4,"timestamp_ms":103,"event":{"user":{"text":"second","images":[]}}}
{"schema_version":3,"seq":5,"timestamp_ms":104,"event":{"assistant":{"text":"done"}}}
`
	const last = second + `{"schema_version":3,"seq":6,"timestamp_ms":105,"event":{"turn_completed":{"files":[]}}}
`
	for _, tc := range []struct {
		name, journal string
		rules, busy   bool
		turns         int
		want          error
	}{
		{"healthy", first + last, false, false, 0, ErrRecoveryNotNeeded},
		{"uncommitted tail", first + last + "{", false, false, 0, ErrRecoveryNotNeeded},
		{"busy", first, false, true, 0, filelock.ErrBusy},
		{"broken first frame", "{broken\n", false, false, 0, ErrRecoveryBoundary},
		{"invalid suffix", first + "{broken\n", false, false, 1, nil},
		{"invalid closing frame", first + second + "{broken\n", false, false, 1, nil},
		{"bad permission rules", first + last, true, false, 2, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo, home := t.TempDir(), t.TempDir()
			if tc.name == "healthy" && runtime.GOOS != "windows" {
				// macOS can provide a temporary directory through an OS symlink.
				tempAlias := filepath.Join(t.TempDir(), "tmp")
				requireOK(t, os.Symlink(t.TempDir(), tempAlias))
				t.Setenv("TMPDIR", tempAlias)
			}
			dir := filepath.Join(home, "sessions", id)
			requireOK(t, os.MkdirAll(dir, 0700))
			h := legacyFixtureHeader(id, repo)
			h.Created, h.Updated = 10, 105
			meta, err := json.Marshal(h)
			requireOK(t, err)
			files := map[string][]byte{"session.json": meta, "events.jsonl": []byte(tc.journal), "session.lock": {}}
			if tc.rules {
				files["permissions.json"] = []byte("{bad")
			}
			for name, body := range files {
				requireOK(t, os.WriteFile(filepath.Join(dir, name), body, 0600))
			}
			var held *os.File
			if tc.busy {
				held, err = filelock.Try(filepath.Join(dir, "session.lock"))
				requireOK(t, err)
			}
			copy, err := Recover(home, repo, id)
			if held != nil {
				requireOK(t, held.Close())
			}
			if !errors.Is(err, tc.want) {
				t.Fatalf("recover = %+v, %v", copy, err)
			}
			for name, want := range files {
				got, err := os.ReadFile(filepath.Join(dir, name))
				requireOK(t, err)
				if !bytes.Equal(got, want) {
					t.Fatalf("changed source %s", name)
				}
			}
			if tc.want != nil {
				if copy.RecoveredID != "" {
					t.Fatal(copy)
				}
				return
			}
			if copy.RecoveredID == id || copy.Turns != tc.turns || copy.PermissionRulesDropped != tc.rules || copy.Status != "recovered" {
				t.Fatal(copy)
			}
			requireOK(t, os.RemoveAll(dir))
			d, err := Inspect(home, repo, copy.RecoveredID, 0)
			requireOK(t, err)
			if len(d.History) != tc.turns || d.History[0].User.Text != "first" || d.History[0].Assistant == nil || *d.History[0].Assistant != "kept" {
				t.Fatal(d)
			}
			s, err := OpenStoredID(home, repo, copy.RecoveredID)
			requireOK(t, err)
			requireOK(t, s.Close())
		})
	}
}
