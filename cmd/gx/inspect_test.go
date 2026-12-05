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

func TestSessionForkCLI(t *testing.T) {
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
	for _, m := range []model.Message{{Role: "user", Content: "first"}, {Role: "assistant", Content: "finished"}, {Role: "user", Content: "pending"}} {
		if err := s.Append(m); err != nil {
			t.Fatal(err)
		}
	}
	run := func(dir string, status int, args ...string) string {
		t.Helper()
		cmd := exec.Command(os.Args[0], append([]string{"-test.run=^TestAskProcess$", "--", "session", "fork"}, args...)...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GX_ASK_CHILD=1", "GX_HOME="+profile, "GX_PROVIDER=unavailable")
		var stdout, stderr strings.Builder
		cmd.Stdout = &stdout
		cmd.Stderr = &stderr
		cmd.Run()
		if cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != status {
			t.Fatalf("%v: %s %s", args, stdout.String(), stderr.String())
		}
		if stdout.Len() > 0 && stderr.Len() > 0 {
			t.Fatalf("unexpected stderr %s", stderr.String())
		}
		if stdout.Len() == 0 {
			return stderr.String()
		}
		return stdout.String()
	}
	var fork session.ForkResult
	out := run(other, 0, "--id="+s.ID(), "--json")
	if json.Unmarshal([]byte(out), &fork) != nil || fork.SourceID != s.ID() || fork.ForkID == s.ID() || fork.Turns != 1 {
		t.Fatal(out)
	}
	resumed, err := session.OpenID(profile, repo, fork.ForkID)
	if err != nil {
		t.Fatal(err)
	}
	defer resumed.Close()
	if got := resumed.Messages(); len(got) != 2 || got[1].Content != "finished" {
		t.Fatal(got)
	}
	for _, tc := range []struct {
		args []string
		exit int
		code string
	}{
		{[]string{"missing-session", "--json"}, 1, "SessionNotFound"},
		{[]string{"last", "--json"}, 1, "NoSavedSessions"},
		{[]string{"--id", "last", "--json"}, 1, "SessionNotFound"},
		{[]string{"id", "--tail", "5", "--json"}, 2, "InvalidSessionForkArgs"},
	} {
		out := run(other, tc.exit, tc.args...)
		var failure struct{ Kind, Code, Error string }
		if json.Unmarshal([]byte(out), &failure) != nil || failure.Kind != "session" || failure.Code != tc.code || failure.Error == "" {
			t.Fatal(out)
		}
	}
	if got := run(repo, 2); !strings.Contains(got, "session fork <last|id>|--id <id> [--json]") {
		t.Fatal(got)
	}
	if got := run(repo, 0, "last"); !strings.Contains(got, "history_turns: 1\nresume: gx --resume ") {
		t.Fatal(got)
	}
}
