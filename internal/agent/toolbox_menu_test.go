package agent

import (
	"context"
	"strings"
	"testing"

	"gx/internal/model"
	"gx/internal/session"
	"gx/internal/workspace"
)

func TestToolboxChangeSurvivesResume(t *testing.T) {
	a, store := newTestAgent(t, "full-access")
	var header string
	turns := 0
	a.Provider = turnFunc(func(_ context.Context, history []model.Message, _ []model.Tool, _ func(string)) (model.Message, error) {
		turns++
		if turns == 1 {
			header = history[0].Content
		}
		if history[0].Content != header {
			t.Fatal("toolbox change rewrote system instructions")
		}
		notes := 0
		for _, m := range history {
			if m.Role == "system" && strings.HasPrefix(m.Content, "The toolbox now holds") {
				notes++
				if !strings.Contains(m.Content, "read_file") {
					t.Fatal(m.Content)
				}
			}
		}
		want := 1
		if turns == 1 {
			want = 0
		}
		if notes != want {
			t.Fatalf("turn %d has %d change notes, want %d", turns, notes, want)
		}
		return model.Message{Role: "assistant", Content: "ok"}, nil
	})
	run := func(text string) {
		t.Helper()
		if err := a.Run(context.Background(), text); err != nil {
			t.Fatal(err)
		}
	}
	run("first")
	a.Workspace.Placement = workspace.ToolPlacement{"read_file": true}
	run("changed")
	id := a.Session.ID()
	if err := a.Session.Close(); err != nil {
		t.Fatal(err)
	}
	var err error
	a.Session, err = session.OpenID(store, a.Workspace.Root, id)
	if err != nil {
		t.Fatal(err)
	}
	run("resumed")
	b, err := a.Session.EngineCheckpoint()
	if err != nil {
		t.Fatal(err)
	}
	if err = a.Session.Close(); err != nil {
		t.Fatal(err)
	}
	a.Session = session.NewEphemeral(a.Workspace.Root)
	if err = a.Session.RestoreEngineCheckpoint(b); err != nil {
		t.Fatal(err)
	}
	run("transferred")
}
