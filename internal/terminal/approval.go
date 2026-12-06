package terminal

import (
	"fmt"
	"strconv"
	"strings"

	"gx/internal/syntax"
)

type approvalChoice struct {
	label, answer string
}

type approvalMenu struct {
	choices  []approvalChoice
	selected int
}

func newApprovalMenu(scope string) *approvalMenu {
	choices := []approvalChoice{{"Yes", "yes"}}
	if scope != "" {
		choices = append(choices, approvalChoice{statusLine("Yes, for this session: "+scope, 160), "session"})
	}
	choices = append(choices, approvalChoice{"No", "no"})
	return &approvalMenu{choices: choices, selected: len(choices) - 1}
}

func (m *approvalMenu) match(text string) int {
	switch strings.ToLower(strings.TrimSpace(text)) {
	case "y", "yes":
		return 0
	case "n", "no":
		return len(m.choices) - 1
	case "session":
		if len(m.choices) == 3 {
			return 1
		}
	}
	for i := range m.choices {
		if text == strconv.Itoa(i+1) {
			return i
		}
	}
	return -1
}

func (m *approvalMenu) answer(text string) string {
	if text == "" {
		return m.choices[m.selected].answer
	}
	if i := m.match(text); i >= 0 {
		return m.choices[i].answer
	}
	return text
}

func (m *approvalMenu) rows(width, height int, typed string, palette syntax.Palette) []string {
	selected := m.selected
	if typed != "" {
		selected = m.match(typed)
	}
	n := min(len(m.choices), max(0, height))
	start := max(0, selected-n+1)
	var rows []string
	for i := start; i < start+n; i++ {
		label := fmt.Sprintf("[%d] %s", i+1, m.choices[i].label)
		marker, slot := "  ", "dim"
		if i == selected {
			marker, slot = "❯ ", "tag"
		}
		lines := []string{marker + label}
		clipPanelLines(lines, width)
		rows = append(rows, palette.Paint(slot, lines[0]))
	}
	if len(rows) < height {
		hint := []string{"↑↓ choose · Enter confirm · Esc cancel"}
		clipPanelLines(hint, width)
		rows = append(rows, palette.Paint("dim", hint[0]))
	}
	return rows
}
