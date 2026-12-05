package terminal

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
)

type slashCommand struct {
	name, description string
	rank              int
}

var slashCommands = func() []slashCommand {
	var commands []slashCommand
	for _, line := range strings.Split(help, "\n") {
		if !strings.HasPrefix(line, "/") {
			break
		}
		usage, description, _ := strings.Cut(line, "  ")
		commands = append(commands, slashCommand{name: strings.Fields(usage)[0], description: strings.TrimSpace(description)})
	}
	return commands
}()

type slashMenu struct {
	items           []slashCommand
	selected, first int
	dismissed       bool
}

func (m *slashMenu) update(c *composer) {
	m.items = nil
	m.selected, m.first = 0, 0
	query := strings.TrimLeft(string(c.text), " \t\r\n")
	if !strings.HasPrefix(query, "/") || strings.ContainsAny(query, " \t\n") {
		m.dismissed = false
		return
	}
	if m.dismissed || c.cursor != len(c.text) {
		return
	}
	for _, command := range slashCommands {
		command.rank = modelMatch(command.name[1:], query[1:])
		if command.rank > 0 {
			m.items = append(m.items, command)
		}
	}
	slices.SortStableFunc(m.items, func(a, b slashCommand) int { return cmp.Compare(b.rank, a.rank) })
}

func (m *slashMenu) rows(width, height int) []string {
	count := min(5, len(m.items), height-3)
	if count < 1 || width < 1 {
		return nil
	}
	m.first = min(m.first, m.selected, len(m.items)-count)
	m.first = max(m.first, m.selected-count+1)
	rows := []string{"commands"}
	for i, item := range m.items[m.first : m.first+count] {
		marker := "  "
		if i+m.first == m.selected {
			marker = "❯ "
		}
		rows = append(rows, fmt.Sprintf("%s%-13s  %s", marker, item.name, item.description))
	}
	if more := len(m.items) - m.first - count; more > 0 {
		rows = append(rows, fmt.Sprintf("↓ %d more", more))
	}
	rows = append(rows, "↑↓ navigate     enter use     esc close")
	for i, line := range rows {
		row := composer{text: []rune(line)}
		rows[i], _ = row.viewport(width)
	}
	return rows
}

func (c *composer) slashKey(k key) bool {
	m := &c.slash
	if len(m.items) == 0 {
		return m.dismissed && k == '\t'
	}
	switch k {
	case up:
		m.selected = (m.selected + len(m.items) - 1) % len(m.items)
	case down:
		m.selected = (m.selected + 1) % len(m.items)
	case 27:
		m.dismissed = true
		m.items = nil
	case '\t', '\r', '\n':
		command := m.items[m.selected].name
		if k == '\t' {
			c.set(command)
			c.slash.update(c)
			return true
		}
		if command == "/image" || command == "/rename" {
			c.set(command + " ")
			return true
		}
		c.set(command)
		return false // Dispatch the completed command through the normal Enter path.
	default:
		return false
	}
	return true
}
