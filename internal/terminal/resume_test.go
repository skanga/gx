package terminal

import (
	"bytes"
	"strings"
	"testing"

	"gx/internal/agent"
	"gx/internal/model"
	"gx/internal/session"
)

func TestExplicitResumeThenQuitPreservesLatestActivity(t *testing.T) {
	root, repo := t.TempDir(), t.TempDir()
	conversation := func(text string) string {
		t.Helper()
		s, err := session.Open(root, repo, false)
		if err != nil {
			t.Fatal(err)
		}
		if err = s.Append(model.Message{Role: "user", Content: text}); err != nil {
			t.Fatal(err)
		}
		if err = s.Close(); err != nil {
			t.Fatal(err)
		}
		return s.ID()
	}
	first := conversation("first 👩‍💻")
	second := conversation("second")
	placeholder, err := session.Open(root, repo, false)
	if err != nil {
		t.Fatal(err)
	}
	var output bytes.Buffer
	term := &Terminal{raw: true, Storage: root, Repo: repo, Agent: &agent.Agent{Session: placeholder}, Out: &output}
	if quit, _ := term.command("/resume " + first + " extra"); quit || term.Agent.Session != placeholder || output.String() != "Unknown command. Try /help.\r\n" {
		t.Fatalf("malformed resume changed sessions or lacked a diagnostic: %q", output.String())
	}
	output.Reset()
	if quit, _ := term.command("/resume " + first); quit || term.Agent.Session.ID() != first {
		t.Fatal("did not switch sessions")
	}
	if !strings.HasPrefix(output.String(), "\x1b[0m\x1b[2J\x1b[3J\x1b[H* session resumed: first 👩‍💻\r\n") {
		t.Fatalf("old scrollback was not cleared before replay: %q", output.String())
	}
	if quit, _ := term.command("/quit"); !quit {
		t.Fatal("quit ignored")
	}
	if err = term.Agent.Session.Close(); err != nil {
		t.Fatal(err)
	}
	resumed, err := session.Open(root, repo, true)
	if err != nil {
		t.Fatal(err)
	}
	defer resumed.Close()
	if resumed.ID() != second {
		t.Fatal("browsing reordered sessions", resumed.ID())
	}
}

func TestResumedTitlePreservesJoinedEmojiAndEscapesTerminalControls(t *testing.T) {
	s := session.NewEphemeral(t.TempDir())
	if _, _, err := s.Rename("Repair 👩‍💻 \u009b31m"); err != nil {
		t.Fatal(err)
	}
	var output bytes.Buffer
	term := &Terminal{Agent: &agent.Agent{Session: s}, Out: &output}
	term.showSessionNotice("resumed")
	if got := output.String(); got != "* session resumed: Repair 👩‍💻 \\u{009b}31m\n" {
		t.Fatalf("resume notice: %q", got)
	}
}
