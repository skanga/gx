package terminal

import (
	"io"
	"testing"

	"gx/internal/agent"
	"gx/internal/model"
	"gx/internal/session"
)

func TestForkPickerSkipsChildMailAfterResume(t *testing.T) {
	root, repo := t.TempDir(), t.TempDir()
	s, err := session.Open(root, repo, false)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { s.Close() }()
	// A user can paste a report verbatim; only the recorded author distinguishes it.
	report := (session.ChildTask{Agent: "reviewer"}).Report("completed", "ok")
	for _, m := range []model.Message{
		{Role: "user", Content: report}, {Role: "assistant", Content: "first answer"},
		{Role: "user", ChildMail: true, Content: report}, {Role: "assistant", Content: "report received"},
		{Role: "user", ChildMail: true, Content: session.ChildMessageHeader + "message"},
	} {
		if err := s.Append(m); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.InterruptTurn("", nil); err != nil {
		t.Fatal(err)
	}
	if err := s.Append(model.Message{Role: "user", Content: "next prompt"}); err != nil {
		t.Fatal(err)
	}
	if err := s.InterruptTurn("", nil); err != nil {
		t.Fatal(err)
	}
	for _, reopen := range []bool{false, true} {
		if reopen {
			id := s.ID()
			if err := s.Close(); err != nil {
				t.Fatal(err)
			}
			next, err := session.OpenID(root, repo, id)
			if err != nil {
				t.Fatal(err)
			}
			s = next
		}
		term := Terminal{Out: io.Discard, Agent: &agent.Agent{Session: s}}
		p := term.openForkPicker()
		if p == nil || len(p.items) != 2 || p.selected != 1 || p.items[1].text != "next prompt" {
			t.Fatalf("reopened=%v, picker=%+v", reopen, p)
		}
		fork, draft, err := s.ForkBefore(root, p.selected)
		if err != nil {
			t.Fatal(err)
		}
		messages := fork.Messages()
		fork.Close()
		if draft.Content != "next prompt" || len(messages) != 5 || !messages[2].ChildMail || !messages[4].ChildMail {
			t.Fatalf("wrong fork boundary: draft=%q, history=%v", draft.Content, messages)
		}
	}
}

func TestForkQuestionKeys(t *testing.T) {
	for _, tc := range []struct {
		ev              inputEvent
		bring, answered bool
	}{
		{inputEvent{key: '\r'}, true, true},
		{inputEvent{key: 'Y'}, true, true},
		{inputEvent{key: 'N'}, false, true},
		{inputEvent{key: 27}, false, true},
		{inputEvent{key: 4}, false, false},
		{inputEvent{key: '\n'}, false, false},
		{inputEvent{pasted: true, line: "y"}, false, false},
	} {
		if bring, answered := forkAnswer(tc.ev); bring != tc.bring || answered != tc.answered {
			t.Errorf("%+v: got %v, %v", tc.ev, bring, answered)
		}
	}
}
