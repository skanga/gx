package terminal

import (
	"io"
	"strings"
	"testing"

	"gx/internal/agent"
	"gx/internal/model"
	"gx/internal/session"
	"gx/internal/workspace"
)

func TestForkPickerSkipsChildMailAfterResume(t *testing.T) {
	root, repo := t.TempDir(), t.TempDir()
	s, err := session.Open(root, repo, false)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { s.Close() }()
	// A user can paste a report verbatim; only the recorded author distinguishes it.
	report := (session.ChildTask{Agent: "reviewer"}).Report("completed", "ok").Message(true)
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

func TestForkPromptPreview(t *testing.T) {
	for _, tc := range []struct{ prompt, want string }{
		{"one two three four five six seven eight nine ten eleven twelve", "one two three\nfour five six\nseven eight…"},
		{"Line one\n\n  \t\nLine four", "Line one\nLine four"},
		{"a\nb\nc\n\n", "a\nb\nc"},
		{"a\nb\nc\n\nd", "a\nb\nc…"},
		{" \n\t", "(empty prompt)"},
		{"a\x1b[2J", "a�[2J"},
	} {
		if got := forkPromptPreview(tc.prompt, 14); got != tc.want {
			t.Errorf("%q: got %q, want %q", tc.prompt, got, tc.want)
		}
	}
}

func TestForkDraftComposerLimit(t *testing.T) {
	atLimit := strings.Repeat("é", pasteLimit/2)
	for _, suffix := range []string{"", "!"} {
		root, repo := t.TempDir(), t.TempDir()
		source, err := session.Open(root, repo, false)
		if err != nil {
			t.Fatal(err)
		}
		m := model.Message{Role: "user", Content: atLimit + suffix, Images: []model.Image{{ID: 1, Name: "sketch"}}}
		if err := source.Append(m); err != nil {
			t.Fatal(err)
		}
		if err := source.Append(model.Message{Role: "assistant", Content: "done"}); err != nil {
			t.Fatal(err)
		}
		term := Terminal{Out: io.Discard, Storage: root, Repo: repo, Agent: &agent.Agent{Session: source, Workspace: &workspace.Workspace{}}}
		draft, err := term.forkBefore(0, false)
		if err != nil {
			t.Fatal(err)
		}
		if term.Agent.Session.ID() == source.ID() {
			t.Fatal("fork did not switch sessions")
		}
		if suffix == "" && (draft.Content != m.Content || len(draft.Images) != 1) {
			t.Fatal("draft at the byte limit was not restored")
		}
		if suffix != "" && (draft.Content != "" || len(draft.Images) != 0) {
			t.Fatal("oversized draft restored")
		}
		if err := term.Agent.Session.Close(); err != nil {
			t.Fatal(err)
		}
	}
}

func TestForkPickerRowsReflowAndAlign(t *testing.T) {
	items := []pickerItem{{text: "one two three four five six seven eight nine ten eleven twelve"}, {text: "short\nsecond line"}}
	want := "  1  one two three\n     four five six\n     seven eight…\n\n  2  short\n     second line\n"
	if got := forkPickerRows(items, 20); got != want {
		t.Fatalf("width 20:\n%s", got)
	}
	if got := forkPickerRows(items, 100); !strings.Contains(got, "eleven twelve\n") {
		t.Fatalf("wide:\n%s", got)
	}
	for len(items) < 10 {
		items = append(items, pickerItem{text: "next"})
	}
	if got := forkPickerRows(items, 20); !strings.HasPrefix(got, "   1  ") || !strings.Contains(got, "  10  next\n") {
		t.Fatalf("unaligned rows:\n%s", got)
	}
}
