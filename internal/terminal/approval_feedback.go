package terminal

import (
	"strings"

	"github.com/rivo/uniseg"
)

func (m *approvalMenu) feedbackDraft() *composer {
	if !m.editing || m.setFeedback == nil {
		return nil
	}
	return m.drafts[m.choices[m.selected].answer]
}

func (m *approvalMenu) editFeedback(ev inputEvent) bool {
	if m.setFeedback == nil {
		return false
	}
	answer := m.choices[m.selected].answer
	if ev.key == '\t' && !ev.pasted {
		m.typedChoice = ""
		if answer == "session" {
			m.moveChoice(down)
			return true
		}
		if m.drafts == nil {
			m.drafts = make(map[string]*composer)
		}
		if m.drafts[answer] == nil {
			m.drafts[answer] = &composer{}
		}
		m.editing = true
		return true
	}
	draft := m.feedbackDraft()
	if draft == nil {
		return false
	}
	if ev.pasted {
		text := strings.Map(func(r rune) rune {
			if r == '\n' || r == '\t' {
				return ' '
			}
			return r
		}, ev.line)
		draft.insertAtSelection([]rune(text), nil)
		return true
	}
	switch ev.key {
	case up, down:
		m.editing = false
		m.moveChoice(ev.key)
	case '\r', '\n', 27, 3, 24, pageUp, pageDown, wheelUp, wheelDown, 26:
		return false
	default:
		draft.editDecision(ev.key)
		return ev.key != 0
	}
	return true
}

func (m *approvalMenu) choiceLabel(index, width int) string {
	choice := m.choices[index]
	draft := m.drafts[choice.answer]
	if draft == nil {
		return choice.label
	}
	if len(draft.text) == 0 {
		if !m.editing || index != m.selected {
			return choice.label
		}
		if choice.answer == "yes" {
			return choice.label + ", and tell gx what to do next"
		}
		return choice.label + ", and tell gx what to do differently"
	}
	prefix := choice.label + ", "
	text, _ := draft.viewport(max(1, width-blockWidth(prefix)))
	return prefix + text
}

// Paint after measuring the row so clipping never counts terminal escapes.
// At the end of a draft the cursor needs a cell of its own.
func (m *approvalMenu) feedbackRow(index int, marker string, width int) (string, bool) {
	d := m.feedbackDraft()
	if index != m.selected || d == nil || len(d.text) == 0 {
		return "", false
	}
	prefix := clipPanelText(marker+m.choices[index].label+", ", max(0, width-1))
	space := width - blockWidth(prefix)
	if d.cursor == len(d.text) {
		space--
	}
	start, stop := d.viewportBounds(d.cursor, max(0, space))
	left := displayText(d.text[start:d.cursor])
	right := displayText(d.text[d.cursor:stop])
	cell := " "
	if right != "" {
		g := uniseg.NewGraphemes(right)
		g.Next()
		cell = g.Str()
		right = right[len(cell):]
	}
	return prefix + left + "\x1b[7m" + cell + "\x1b[27m" + right, true
}

func (m *approvalMenu) submitFeedback(answer string) {
	if m.setFeedback == nil {
		return
	}
	if draft := m.drafts[answer]; draft != nil && len(draft.text) > 0 {
		m.setFeedback(string(draft.text))
	}
}

func (m *approvalMenu) feedbackHint() string {
	if m.setFeedback == nil {
		return ""
	}
	if m.choices[m.selected].answer == "session" {
		return "Tab options · "
	}
	return "Tab amend · "
}
