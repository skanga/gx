package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"gx/internal/model"
	"gx/internal/session"
)

func TestSavedSessionsCLI(t *testing.T) {
	profile := t.TempDir()
	work := t.TempDir()
	other := t.TempDir()
	for _, repo := range []string{work, other} {
		if err := os.Mkdir(filepath.Join(repo, ".git"), 0700); err != nil {
			t.Fatal(err)
		}
	}
	run := func(repo string, args ...string) string {
		t.Helper()
		cmd := exec.Command(os.Args[0], append([]string{"-test.run=^TestAskProcess$", "--", "sessions"}, args...)...)
		cmd.Dir = repo
		cmd.Env = append(os.Environ(), "GX_HOME="+profile, "GX_ASK_CHILD=1")
		b, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatal(err, string(b))
		}
		return string(b)
	}
	if s := run(work, "--json"); strings.TrimSpace(s) != `{"kind":"sessions","count":0,"sessions":[]}` {
		t.Fatal(s)
	}
	for _, repo := range []string{work, work, other} {
		s, err := session.Open(profile, repo, false)
		if err != nil {
			t.Fatal(err)
		}
		if err = s.Append(model.Message{Role: "user", Content: "Review the changes\nand test them"}); err != nil {
			t.Fatal(err)
		}
		if err = s.Close(); err != nil {
			t.Fatal(err)
		}
	}
	page := func(args ...string) session.Page {
		t.Helper()
		var p session.Page
		if err := json.Unmarshal([]byte(run(work, args...)), &p); err != nil {
			t.Fatal(err)
		}
		return p
	}
	first := page("ls", "--limit", "1", "--json")
	if first.Count != 1 || !first.More || first.Cursor == "" {
		t.Fatal(first)
	}
	item := first.Sessions[0]
	if item.Title != "Review the changes" || item.Turns != 1 || item.Preview == nil || *item.Preview != "Review the changes\nand test them" || item.Created <= 0 || item.Updated < item.Created {
		t.Fatal(item)
	}
	next := page("--cursor", first.Cursor, "--json")
	if next.Count != 1 || next.More || next.Sessions[0].ID == item.ID {
		t.Fatal(next)
	}
	if got := page("--all", "--json"); got.Count != 3 {
		t.Fatal(got)
	}
	if got := run(work); !strings.Contains(got, "TITLE") || !strings.Contains(got, item.ID) {
		t.Fatal(got)
	}
}
