package terminal

import "strings"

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
	case left, right, wordLeft, wordRight, home, end, 8, 127, del, deleteWordLeft, deleteWordRight, 1, 2, 4, 5, 6, 11, 21, 23:
		draft.edit(ev.key)
	case '\r', '\n', 27, 3, 24, pageUp, pageDown, wheelUp, wheelDown, 26:
		return false
	default:
		if ev.key >= 32 && ev.key <= 0x10ffff {
			draft.edit(ev.key)
		}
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
	text, back := draft.viewport(max(1, width-blockWidth(prefix)-1))
	if m.editing && index == m.selected {
		split := len(clipPanelText(text, max(0, blockWidth(text)-back)))
		text = text[:split] + "▏" + text[split:]
	}
	return prefix + text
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
