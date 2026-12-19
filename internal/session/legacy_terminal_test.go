package session

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
)

func TestResumeLegacyHostedTerminal(t *testing.T) {
	home, repo := t.TempDir(), t.TempDir()
	const id = "TerminalRoot"
	session := filepath.Join(home, "sessions", id)
	source := filepath.Join(session, "terminal")
	target := filepath.Join(home, "terminal", id, "terminal")
	for _, dir := range []string{filepath.Join(source, "proofs"), filepath.Join(source, "state"), target} {
		requireOK(t, os.MkdirAll(dir, 0700))
	}
	header, err := json.Marshal(legacyFixtureHeader(id, repo))
	requireOK(t, err)
	requireOK(t, os.WriteFile(filepath.Join(session, "session.json"), header, 0600))
	requireOK(t, os.WriteFile(filepath.Join(session, "events.jsonl"), nil, 0600))
	requireOK(t, os.WriteFile(filepath.Join(target, "stale"), []byte("obsolete"), 0600))
	stage := filepath.Join(filepath.Dir(target), ".gx-terminal-import")
	requireOK(t, os.Mkdir(stage, 0700))
	requireOK(t, os.WriteFile(filepath.Join(stage, "abandoned"), nil, 0600))
	content := map[string][]byte{"state/journal.bin": {0, 0xff, 13, 10, 0x1b}, "state/record.json": []byte(`{"lifecycle":"lost"}`), "proofs/proof.bin": {0x80, 0, 1}}
	for path, data := range content {
		requireOK(t, os.WriteFile(filepath.Join(source, path), data, 0644))
	}
	deep := source
	for i := 1; i <= 8; i++ {
		deep = filepath.Join(deep, strconv.Itoa(i))
		requireOK(t, os.Mkdir(deep, 0700))
	}
	if runtime.GOOS != "windows" {
		requireOK(t, os.Chmod(filepath.Dir(target), 0755))
		requireOK(t, os.Chmod(source, 0755))
		requireOK(t, os.Chmod(filepath.Join(source, "state"), 0777))
		requireOK(t, os.Symlink(filepath.Join(session, "session.json"), filepath.Join(source, "link")))
	}
	s, err := OpenStoredID(home, repo, id)
	requireOK(t, err)
	notices := strings.Join(s.TakeConversionNotices(), "\n")
	if !strings.Contains(notices, "converted without terminal/1/2/3/4/5/6/7/8 because it is nested deeper") || !strings.Contains(notices, filepath.Join("sessions", id)+" keeps it.") {
		t.Fatal(notices)
	}
	if runtime.GOOS != "windows" && !strings.Contains(notices, "converted without terminal/link because it is not a file or folder") {
		t.Fatal(notices)
	}
	if len(s.TakeConversionNotices()) != 0 {
		t.Fatal("repeated conversion notice")
	}
	requireOK(t, s.Close())
	for path, data := range content {
		read, err := os.ReadFile(filepath.Join(source, path))
		requireOK(t, err)
		if !bytes.Equal(data, read) {
			t.Fatal("source changed", path)
		}
	}
	requireOK(t, os.RemoveAll(session))
	s, err = OpenStoredID(home, repo, id)
	requireOK(t, err)
	requireOK(t, s.Close())
	for path, data := range content {
		dst := filepath.Join(target, path)
		read, err := os.ReadFile(dst)
		requireOK(t, err)
		if !bytes.Equal(data, read) {
			t.Fatal("lost terminal data", path)
		}
		if runtime.GOOS != "windows" {
			info, err := os.Stat(dst)
			requireOK(t, err)
			if info.Mode().Perm() != 0600 {
				t.Fatal(path, info.Mode())
			}
		}
	}
	for _, path := range []string{"link", "stale", "abandoned", "1/2/3/4/5/6/7/8"} {
		if _, err := os.Lstat(filepath.Join(target, path)); !errors.Is(err, os.ErrNotExist) {
			t.Fatal(path, err)
		}
	}
	if _, err := os.Stat(filepath.Join(target, "1/2/3/4/5/6/7")); err != nil {
		t.Fatal(err)
	}
}
