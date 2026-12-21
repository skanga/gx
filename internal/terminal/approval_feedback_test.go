package terminal

import (
	"strings"
	"testing"
)

func TestApprovalPasteFocusFollowsDraft(t *testing.T) {
	var feedback string
	menu := newApprovalMenu("shell")
	menu.setFeedback = func(s string) { feedback = s }
	menu.selected = 0
	q := &question{approval: menu}
	focus := func() pasteTarget { return focusedPasteTarget(q, nil, nil, false) }
	if !focus().blocked {
		t.Fatal("unamended approval accepted a paste")
	}
	menu.editFeedback(inputEvent{key: '\t'})
	yes := focus()
	if yes.answer == nil || yes.answer != menu.drafts["yes"] {
		t.Fatal("missing Yes draft")
	}
	menu.editFeedback(inputEvent{pasted: true, line: "keep this draft"})
	menu.editFeedback(inputEvent{key: up})
	if !focus().blocked {
		t.Fatal("changing the selection kept the editor active")
	}
	menu.editFeedback(inputEvent{key: '\t'})
	no := focus()
	if no.answer == nil || no.answer != menu.drafts["no"] || no == yes {
		t.Fatal("wrong No draft")
	}
	menu.editFeedback(inputEvent{pasted: true, line: "1\tdeny\nplease"})
	if feedback != "" || menu.choices[menu.selected].answer != "no" {
		t.Fatal("paste changed or submitted a decision")
	}
	menu.submitFeedback("no")
	if feedback != "1 deny please" || string(yes.answer.text) != "keep this draft" {
		t.Fatal(feedback, yes.answer.text)
	}
}

func TestForkConfirmationBlocksPaste(t *testing.T) {
	p := &sessionPicker{label: "Fork", forkQuestion: 1}
	if !focusedPasteTarget(nil, p, nil, false).blocked {
		t.Fatal("fork confirmation accepted paste")
	}
	p.forkQuestion = 0
	if focusedPasteTarget(nil, p, nil, false).blocked {
		t.Fatal("fork list still blocked")
	}
}

func TestApprovalTypedChoices(t *testing.T) {
	for text, want := range map[string]string{"y": "yes", "YES": "yes", "n": "no", "No": "no", "session": "session"} {
		m := newApprovalMenu("shell")
		for _, r := range text {
			if !m.decisionKey(inputEvent{key: key(r)}) {
				t.Fatalf("unhandled %q", r)
			}
		}
		if m.decisionKey(inputEvent{key: '\r'}) || m.answer("") != want {
			t.Errorf("%s selected %s", text, m.answer(""))
		}
	}
	m := newApprovalMenu("shell")
	if !m.decisionKey(inputEvent{pasted: true, line: "yes"}) || m.answer("") != "no" {
		t.Fatal("paste selected an answer")
	}
	for _, r := range "not yes" {
		m.decisionKey(inputEvent{key: key(r)})
	}
	if m.answer("") != "no" || !m.decisionKey(inputEvent{key: '\r'}) {
		t.Fatal("unrelated typing became an answer")
	}
}

// Port the focused editor sequence in fx's tui-decision-prompts tests.
func TestApprovalAmendmentEditorAliases(t *testing.T) {
	m := newApprovalMenu("shell")
	var feedback string
	m.setFeedback = func(s string) { feedback = s }
	m.editFeedback(inputEvent{key: '\t'})
	for _, step := range []struct{ input, want string }{
		{"alpha beta gamma\x01[\x05]\x02B\x06F", "[alpha beta gammaB]F"},
		{"\x15alpha beta gamma\x17W", "alpha beta W"},
		{"\x15alpha beta\x01\x1bd", "beta"},
		{"\x05\x1b\x7f", ""},
		{"left right\x01\x06\x0b", "l"},
	} {
		queue := make(chan inputEvent, len(step.input)+1)
		readInput(strings.NewReader(step.input), true, queue, nil)
		close(queue)
		for ev := range queue {
			if !ev.eof && !m.editFeedback(ev) {
				t.Fatalf("unhandled %+v", ev)
			}
		}
		if got := string(m.feedbackDraft().text); got != step.want {
			t.Fatalf("after %q got %q want %q", step.input, got, step.want)
		}
	}
	m.submitFeedback("no")
	if feedback != "l" {
		t.Fatal(feedback)
	}
}

func TestApprovalFeedbackDraftBoundaries(t *testing.T) {
	menu := newApprovalMenu("shell")
	menu.setFeedback = func(string) {}
	menu.selected = 0
	for _, k := range []key{'\t', 'a', 'b', draftStart, 'X', draftEnd, 'Y'} {
		menu.editFeedback(inputEvent{key: k})
	}
	if got := menu.feedbackDraft().expandedDraft(); got != "XabY" {
		t.Fatalf("feedback %q", got)
	}
}

func TestApprovalFeedbackCursor(t *testing.T) {
	m := newApprovalMenu("shell")
	m.setFeedback = func(string) {}
	m.selected = 0
	m.editFeedback(inputEvent{key: '\t'})
	m.editFeedback(inputEvent{pasted: true, line: strings.Repeat("a", 200) + "界e\u0301"})
	for _, want := range []string{"界e\u0301\x1b[7m \x1b[27m", "界\x1b[7me\u0301\x1b[27m", "\x1b[7m界\x1b[27m"} {
		line, ok := m.feedbackRow(0, "❯ [1] ", 22)
		plain := strings.NewReplacer("\x1b[7m", "", "\x1b[27m", "").Replace(line)
		if !ok || !strings.Contains(line, want) || blockWidth(plain) != 22 {
			t.Fatalf("expected %q in 22 cells, got %q", want, line)
		}
		m.editFeedback(inputEvent{key: left})
	}
}
