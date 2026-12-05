package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"gx/internal/model"
	"gx/internal/session"
)

func TestDoctorFixOrphanedSessionFolders(t *testing.T) {
	profile := filepath.Join(t.TempDir(), "profile")
	repo := t.TempDir()
	mkdir := func(path string) {
		t.Helper()
		if err := os.MkdirAll(path, 0700); err != nil {
			t.Fatal(err)
		}
	}
	mkdir(filepath.Join(repo, ".git"))
	other := t.TempDir()
	live, err := session.Open(profile, other, false)
	if err != nil {
		t.Fatal(err)
	}
	defer live.Close()
	saved, err := session.Open(profile, other, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := saved.Append(model.Message{Role: "user", Content: "a different workspace"}); err != nil {
		t.Fatal(err)
	}
	if err := saved.Close(); err != nil {
		t.Fatal(err)
	}
	paths, err := filepath.Glob(filepath.Join(profile, "sessions", "*", saved.ID()+".json"))
	if err != nil || len(paths) != 1 {
		t.Fatal(paths, err)
	}
	// A damaged snapshot still owns its files.
	if err := os.WriteFile(paths[0], []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	mkdir(filepath.Join(profile, "sessions", "v2", "OlderSession"))
	mkdir(filepath.Join(profile, "sessions", "LegacySession"))
	old := time.Now().Add(-48 * time.Hour)
	sentinel := filepath.Join(t.TempDir(), "outside")
	if err := os.WriteFile(sentinel, []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, root := range []string{"session-files", "terminal"} {
		for _, id := range []string{"OldOrphan0001", "NewOrphan0002", saved.ID(), live.ID(), "OlderSession", "LegacySession", "invalid id", "V2"} {
			path := filepath.Join(profile, root, id)
			mkdir(filepath.Join(path, "nested"))
			if err := os.WriteFile(filepath.Join(path, "nested", "payload"), []byte("data"), 0600); err != nil {
				t.Fatal(err)
			}
			if id == "OldOrphan0001" && runtime.GOOS != "windows" {
				if err := os.Symlink(filepath.Dir(sentinel), filepath.Join(path, "linked")); err != nil {
					t.Fatal(err)
				}
			}
			if id != "NewOrphan0002" {
				if err := os.Chtimes(path, old, old); err != nil {
					t.Fatal(err)
				}
			}
		}
	}
	run := func(args ...string) diagnosis {
		t.Helper()
		cmd := exec.Command(os.Args[0], append([]string{"-test.run=^TestAskProcess$", "--", "doctor", "--json"}, args...)...)
		cmd.Dir = repo
		cmd.Env = append(os.Environ(), "GX_ASK_CHILD=1", "GX_HOME="+profile, "GX_PROVIDER=chat", "GX_MODEL=test", "GX_BASE_URL=https://fixture.invalid", "GX_MODE=ask")
		raw, err := cmd.CombinedOutput()
		var report diagnosis
		if err != nil || json.Unmarshal(raw, &report) != nil {
			t.Fatal(err, string(raw))
		}
		return report
	}
	check := func(report diagnosis, part string) bool {
		for _, c := range report.Checks {
			if c.Name == "session" && strings.Contains(c.Detail, part) {
				return true
			}
		}
		return false
	}
	if !check(run(), "2 old terminal or side folder(s)") {
		t.Fatal("missing orphan report")
	}
	for _, root := range []string{"session-files", "terminal"} {
		if _, err := os.Stat(filepath.Join(profile, root, "OldOrphan0001")); err != nil {
			t.Fatal(err)
		}
	}
	if !check(run("--fix", "--deep"), "removed 2 terminal or side folder(s)") {
		t.Fatal("missing cleanup report")
	}
	for _, root := range []string{"session-files", "terminal"} {
		if _, err := os.Stat(filepath.Join(profile, root, "OldOrphan0001")); !os.IsNotExist(err) {
			t.Fatal("old orphan survived", err)
		}
		for _, id := range []string{"NewOrphan0002", saved.ID(), live.ID(), "OlderSession", "LegacySession", "invalid id", "V2"} {
			if _, err := os.Stat(filepath.Join(profile, root, id, "nested", "payload")); err != nil {
				t.Fatal(err)
			}
		}
	}
	if _, err := os.Stat(sentinel); err != nil {
		t.Fatal(err)
	}
	if check(run("--fix"), "removed") {
		t.Fatal("repeat cleanup reported a removal")
	}
}
