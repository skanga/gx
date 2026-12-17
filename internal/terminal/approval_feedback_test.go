package terminal

import "testing"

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
