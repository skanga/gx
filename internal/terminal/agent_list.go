package terminal

import (
	"fmt"
	"os"
	"slices"
	"strings"

	"gx/internal/session"
)

type agentListRow struct {
	agent  session.LiveAgent
	branch string
}

type agentList struct {
	drafts           map[string]*composer
	approval         *question
	approvalOffset   int
	notice           string
	rows             []agentListRow
	selected, origin string
	browsing         bool
	sourceID         string
	generation       os.FileInfo
}

func (l *agentList) refresh(s *session.Session) {
	root := session.LiveAgent{ID: s.ID(), Name: "main", State: "idle"}
	if s.HasPendingTurn() {
		root.State = "working"
	}
	l.rows = []agentListRow{{agent: root}}
	l.addChildren(s.AgentRoster(), "")
	if l.index(l.selected) < 0 {
		l.selected = root.ID
	}
}

func (l *agentList) addChildren(children []session.LiveAgent, indent string) {
	for i, child := range children {
		branch, next := "├ ", "│ "
		if i == len(children)-1 {
			branch, next = "└ ", "  "
		}
		l.rows = append(l.rows, agentListRow{child, indent + branch})
		l.addChildren(child.Agents, indent+next)
	}
}

func (l *agentList) index(id string) int {
	return slices.IndexFunc(l.rows, func(row agentListRow) bool { return row.agent.ID == id })
}

func (l *agentList) draft() *composer {
	c := l.drafts[l.selected]
	if c == nil {
		c = new(composer)
		l.drafts[l.selected] = c
	}
	return c
}

func (l *agentList) editChild(ev inputEvent, busy bool) (string, bool) {
	if l.browsing || l.index(l.selected) <= 0 {
		return "", false
	}
	c := l.draft()
	switch {
	case ev.pasted:
		c.insertPaste(ev.line, false)
	case ev.key == '\r' || ev.key == '\n':
		prompt := c.expandedDraft()
		if strings.TrimSpace(prompt) == "" {
			return "", true
		}
		if busy {
			l.notice = "A turn is running. Press Enter to send this draft when it finishes."
			return "", true
		}
		c.remember(prompt)
		l.notice = ""
		return prompt, true
	case ev.key == down && len(c.text) == 0 && c.index == len(c.history):
		l.browsing = true
		l.origin = l.selected
	case ev.key == 24 || ev.key == 27 || ev.key == 3 || ev.key == 15 || ev.key == pageUp || ev.key == pageDown || ev.key == wheelUp || ev.key == wheelDown:
		return "", false
	default:
		c.edit(ev.key)
	}
	l.notice = ""
	return "", true
}

func (l *agentList) approvalInput(k key) (string, bool) {
	m := l.approval.approval
	switch k {
	case up:
		m.selected = max(0, m.selected-1)
	case down:
		m.selected = min(len(m.choices)-1, m.selected+1)
	case 'y', 'Y':
		m.selected = 0
	case 'n', 'N':
		m.selected = len(m.choices) - 1
	case pageDown:
		l.approvalOffset += 5
	case pageUp:
		l.approvalOffset = max(0, l.approvalOffset-5)
	case '\r', '\n':
		return m.answer(""), true
	case 27, 3:
		return "no", true
	}
	return "", false
}

// A return to main closes the alternate screen and restores its composer.
func (l *agentList) input(k key) bool {
	if !l.browsing {
		switch k {
		case 24:
			l.browsing = true
			l.origin = l.selected
		case 27, 3, 15:
			return true
		}
		return false
	}
	i := l.index(l.selected)
	switch k {
	case up:
		if i > 0 {
			l.selected = l.rows[i-1].agent.ID
			return false
		}
		fallthrough
	case 27, 3, 24:
		l.selected = l.origin
		l.browsing = false
	case down:
		if i+1 < len(l.rows) {
			l.selected = l.rows[i+1].agent.ID
		}
	case '\r', '\n':
		l.browsing = false
	}
	return !l.browsing && l.index(l.selected) <= 0
}

func (l *agentList) footer(height, width int) []string {
	if !l.browsing {
		prompt, _ := l.draft().viewport(max(1, width-4))
		lines := []string{"PgUp/PgDn scroll · Ctrl+X agents · Esc main", "> " + clean(prompt)}
		if l.notice != "" {
			lines = append([]string{l.notice}, lines...)
		}
		return lines
	}
	count := len(l.rows)
	limit := min(count, max(0, height-4))
	start := max(0, min(l.index(l.selected)-limit/2, count-limit))
	lines := []string{fmt.Sprintf("Agents %d", count)}
	for _, row := range l.rows[start : start+limit] {
		marker := "  "
		if row.agent.ID == l.selected {
			marker = "› "
		}
		lines = append(lines, marker+row.branch+row.agent.Name+"  "+row.agent.State)
	}
	return append(lines, "↑/↓ preview · Enter switch · Esc back")
}

func agentDraftShortcut(c *composer) string {
	if len(c.text) == 0 && c.index == len(c.history) {
		return "main ↓"
	}
	return "main · Ctrl+X"
}
