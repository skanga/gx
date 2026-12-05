package terminal

import (
	"io"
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
	first := conversation("first")
	second := conversation("second")
	placeholder, err := session.Open(root, repo, false)
	if err != nil {
		t.Fatal(err)
	}
	term := &Terminal{Storage: root, Repo: repo, Agent: &agent.Agent{Session: placeholder}, Out: io.Discard}
	if quit, _ := term.command("/resume " + first); quit || term.Agent.Session.ID() != first {
		t.Fatal("did not switch sessions")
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
