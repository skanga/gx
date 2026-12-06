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
	label  string
}

type agentList struct {
	drafts           map[string]*composer
	approval         *question
	approvalOffset   int
	notice           string
	rows             []agentListRow
	selected, origin string
	browsing         bool
	armedID          string
	editKey          key
	closeError       string
	search           composer
	matches          []agentListRow
	labels           map[string]session.AgentSearchLabels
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
	if l.armedID != l.selected {
		l.armedID = ""
	}
	l.matches = l.rows
	query := foldAgentSearch(string(l.search.text))
	if !l.browsing || query == "" {
		return
	}
	if l.labels == nil {
		l.labels = make(map[string]session.AgentSearchLabels)
	}
	l.matches = nil
	for _, row := range l.rows {
		var labels session.AgentSearchLabels
		if row.agent.ID == root.ID {
			labels.Title = s.CurrentTitle()
		} else {
			labels = row.agent.SearchLabels(l.labels[row.agent.ID])
			l.labels[row.agent.ID] = labels
		}
		if strings.Contains(foldAgentSearch(row.agent.Name), query) || strings.Contains(foldAgentSearch(labels.Title), query) || strings.Contains(foldAgentSearch(labels.Purpose), query) {
			row.branch = ""
			row.label = labels.Title
			if row.label == "" {
				row.label = labels.Purpose
			}
			l.matches = append(l.matches, row)
		}
	}
	if len(l.matches) > 0 && l.matchIndex() < 0 {
		l.selected = l.matches[0].agent.ID
	}
}

func foldAgentSearch(s string) string {
	return strings.Map(func(r rune) rune {
		if r >= 'A' && r <= 'Z' {
			return r + 'a' - 'A'
		}
		return r
	}, s)
}

func (l *agentList) addChildren(children []session.LiveAgent, indent string) {
	for i, child := range children {
		branch, next := "├ ", "│ "
		if i == len(children)-1 {
			branch, next = "└ ", "  "
		}
		l.rows = append(l.rows, agentListRow{agent: child, branch: indent + branch})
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

func (l *agentList) editChild(ev inputEvent) (string, bool) {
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

func (l *agentList) matchIndex() int {
	return slices.IndexFunc(l.matches, func(row agentListRow) bool { return row.agent.ID == l.selected })
}

// A held delete key may empty the query. It must be released and followed
// by another key before it can arm a close.
func (l *agentList) closeKey(k key, closeChild func(session.LiveAgent) error) bool {
	if !l.browsing {
		return false
	}
	if k == 8 {
		k = 127
	}
	if k != l.editKey {
		l.editKey = 0
	}
	l.closeError = ""
	if k != del && k != 127 {
		l.armedID = ""
		return false
	}
	if len(l.search.text) != 0 {
		l.editKey = k
		l.armedID = ""
		return false
	}
	index := l.index(l.selected)
	if l.editKey == k || index <= 0 {
		return true
	}
	if l.armedID != l.selected {
		l.armedID = l.selected
		return true
	}
	l.armedID = ""
	if err := closeChild(l.rows[index].agent); err != nil {
		l.closeError = clean(err.Error())
		return true
	}
	l.selected = l.rows[index-1].agent.ID
	return true
}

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
	i := l.matchIndex()
	switch k {
	case up, 11:
		if i > 0 {
			l.selected = l.matches[i-1].agent.ID
			return false
		}
		if i < 0 {
			return false
		}
		l.browsing = false
	case 27, 3, 24:
		if k == 27 && len(l.search.text) != 0 {
			l.search = composer{}
			return false
		}
		if l.index(l.origin) >= 0 {
			l.selected = l.origin
		}
		l.browsing = false
	case down, '\n':
		if i+1 < len(l.matches) {
			l.selected = l.matches[i+1].agent.ID
		}
	case '\r':
		l.browsing = false
	case left, right, 8, 127, del:
		l.search.edit(k)
	default:
		if k >= 32 && k <= 0x10ffff {
			l.search.edit(k)
		}
	}
	if !l.browsing {
		l.search = composer{}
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
	count := len(l.matches)
	limit := min(count, max(0, height-4))
	start := max(0, min(l.matchIndex()-limit/2, count-limit))
	query, _ := l.search.viewport(max(1, width-8))
	lines := []string{fmt.Sprintf("Agents %d", count), "Search: " + clean(query)}
	for _, row := range l.matches[start : start+limit] {
		marker := "  "
		if row.agent.ID == l.selected {
			marker = "› "
		}
		line := marker + row.branch + row.agent.Name + "  " + row.agent.State
		if row.label != "" {
			line += "  " + strings.Join(strings.Fields(clean(row.label)), " ")
		}
		lines = append(lines, line)
	}
	if l.closeError != "" {
		return append(lines, l.closeError)
	}
	if l.armedID != "" {
		return append(lines, "Press Delete again to close this subagent")
	}
	if len(l.search.text) > 0 {
		return append(lines, "↑/↓ preview · Enter switch · Esc clear")
	}
	if l.index(l.selected) > 0 {
		return append(lines, "↑/↓ preview · Enter switch · Delete close · Esc back")
	}
	return append(lines, "↑/↓ preview · Enter switch · Esc back")
}

func agentDraftShortcut(c *composer) string {
	if len(c.text) == 0 && c.index == len(c.history) {
		return "main ↓"
	}
	return "main · Ctrl+X"
}
