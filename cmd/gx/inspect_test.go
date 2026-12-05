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

func TestInspectSessionCLI(t *testing.T) {
	profile, repo, other := t.TempDir(), t.TempDir(), t.TempDir()
	for _, dir := range []string{repo, other} {
		if err := os.Mkdir(filepath.Join(dir, ".git"), 0700); err != nil {
			t.Fatal(err)
		}
	}
	s, err := session.Open(profile, repo, false)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	appendMessage := func(role, text string) {
		t.Helper()
		if err := s.Append(model.Message{Role: role, Content: text}); err != nil {
			t.Fatal(err)
		}
	}
	for _, text := range []string{"one", "two", "three"} {
		appendMessage("user", text)
		appendMessage("assistant", "answer "+text)
	}
	appendMessage("user", "ongoing")
	files, err := filepath.Glob(filepath.Join(profile, "sessions", "*", s.ID()+".json"))
	if err != nil || len(files) != 1 {
		t.Fatal(files, err)
	}
	before, err := os.ReadFile(files[0])
	if err != nil {
		t.Fatal(err)
	}
	command := func(dir string, args ...string) string {
		t.Helper()
		cmd := exec.Command(os.Args[0], append([]string{"-test.run=^TestAskProcess$", "--", "session"}, args...)...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GX_ASK_CHILD=1", "GX_HOME="+profile)
		b, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatal(err, string(b))
		}
		return string(b)
	}
	var detail session.Detail
	raw := command(other, "--id", s.ID(), "--tail", "2", "--json")
	if err = json.Unmarshal([]byte(raw), &detail); err != nil || detail.Total != 3 || detail.First != 2 || len(detail.History) != 2 || detail.History[0].User.Text != "two" || detail.History[1].Assistant != "answer three" {
		t.Fatal(raw, err)
	}
	text := command(repo, "last", "--tail", "1")
	if !strings.Contains(text, "[turn 3]\n[user]\nthree\n[assistant]\nanswer three") || strings.Contains(text, "ongoing") {
		t.Fatal(text)
	}
	if raw := command(repo, "last", "--json"); !strings.Contains(raw, `"kind":"session_summary"`) {
		t.Fatal(raw)
	}
	after, err := os.ReadFile(files[0])
	if err != nil || string(after) != string(before) {
		t.Fatal("inspection changed snapshot", err)
	}
	if err = s.MarkInterrupted(); err != nil {
		t.Fatal(err)
	}
	if raw := command(repo, s.ID(), "--tail", "1", "--json"); !strings.Contains(raw, `"kind":"interrupted"`) {
		t.Fatal(raw)
	}
}
