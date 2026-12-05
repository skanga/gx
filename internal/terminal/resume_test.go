package terminal

import (
	"io"
	"testing"

	"gx/internal/agent"
	"gx/internal/model"
	"gx/internal/session"
)

func TestExplicitResumeThenQuitSelectsTheSameSession(t *testing.T) {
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
	conversation("second")
	placeholder, err := session.Open(root, repo, false)
	if err != nil {
		t.Fatal(err)
	}
	term := &Terminal{Storage: root, Repo: repo, Agent: &agent.Agent{Session: placeholder}, Out: io.Discard}
	if term.command("/resume "+first) || term.Agent.Session.ID() != first {
		t.Fatal("did not switch sessions")
	}
	if !term.command("/quit") {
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
	if resumed.ID() != first {
		t.Fatal("lost explicit selection", resumed.ID())
	}
}
