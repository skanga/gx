package terminal

import (
	"testing"

	"gx/internal/agent"
)

func TestQuestionPasteTakesFocus(t *testing.T) {
	for _, under := range []pasteTarget{{login: &loginInput{key: newHiddenKeyInput()}}, {picker: &sessionPicker{label: "Fork"}}} {
		b := choiceBatch(agent.Question{Text: "Answer?", Options: []agent.QuestionOption{{Label: "A"}, {Label: "B"}}}, 0)
		q := &question{batch: b}
		focus := func(q *question) pasteTarget { return focusedPasteTarget(q, under.picker, under.login, false) }
		if !focus(q).blocked {
			t.Fatal("choice-only prompt accepted paste")
		}
		b.choicesOnly = false
		if !focus(q).blocked {
			t.Fatal("listed option accepted paste")
		}
		b.input(inputEvent{key: up})
		target := focus(q)
		if target != (pasteTarget{answer: &b.drafts[0]}) {
			t.Fatal("question did not take focus")
		}
		var r terminalClipboardRead
		packet := func(q *question, body string) clipboardResult {
			return r.receiveAt(clipboardWireEvent{packet: "type=read:status=" + body}, focus(q))
		}
		packet(q, "OK:pw=c2VjcmV0")
		packet(q, "DATA:mime=Lg==;dGV4dC9wbGFpbg==")
		listing := packet(q, "DONE")
		if listing.offer == nil {
			t.Fatal("missing text offer")
		}
		r.target = target
		r.eventMIME, _ = listing.offer.readRequest(false)
		r.wait(escapeWait)
		packet(q, "OK")
		packet(q, "DATA:mime=dGV4dC9wbGFpbg==;YW5zd2Vy")
		reply := packet(q, "DONE")
		if reply.text != "answer" {
			t.Fatal(reply)
		}
		b.input(inputEvent{pasted: true, line: reply.text})
		if done, cancel := b.input(inputEvent{key: '\r'}); !done || cancel || b.answers[0] != "answer" {
			t.Fatal(b.answers)
		}
		if focus(nil) != under {
			t.Fatal("underlying input changed")
		}
		// A late answer must not fall through to the previous field.
		r.target = target
		r.eventMIME, _ = listing.offer.readRequest(false)
		r.wait(escapeWait)
		packet(q, "OK")
		packet(q, "DATA:mime=dGV4dC9wbGFpbg==;YW5zd2Vy")
		if late := packet(nil, "DONE"); late.text != "" || late.image != nil || r.timer != nil {
			t.Fatal("stale paste was delivered")
		}
	}
}

func TestQuestionMultilineBoundaries(t *testing.T) {
	for _, keys := range [][2]key{{home, end}, {1, 5}, {draftStart, draftEnd}} {
		b := choiceBatch(agent.Question{Options: []agent.QuestionOption{{Label: "A"}}}, 0)
		b.choicesOnly = false
		b.input(inputEvent{key: up})
		b.input(inputEvent{pasted: true, line: "alpha\nbeta"})
		for _, k := range []key{keys[0], 'X', keys[1], 'Y', 21, 21, 'Z', '\r'} {
			b.input(inputEvent{key: k})
		}
		if b.answers[0] != "XalphaZ" {
			t.Errorf("keys %v got %q", keys, b.answers[0])
		}
	}
}
