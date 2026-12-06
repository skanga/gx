package terminal

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"time"

	"gx/internal/mcp"
	"gx/internal/syntax"
)

type slashCommand struct {
	name, description, usage string
	rank                     int
}

var slashCommands = func() []slashCommand {
	var commands []slashCommand
	for _, line := range strings.Split(help, "\n") {
		if !strings.HasPrefix(line, "/") {
			break
		}
		usage, description, _ := strings.Cut(line, "  ")
		commands = append(commands, slashCommand{name: strings.Fields(usage)[0], usage: usage, description: strings.TrimSpace(description)})
	}
	return commands
}()

type slashMenu struct {
	items           []slashCommand
	selected, first int
	dismissed       bool
	command         string
	moreArguments   bool
	suffix          string
	suffixVisible   bool
	servers         []mcp.Server
	copySource      []string
	copyLabels      []string
	themeRows       []slashCommand
	loaded          time.Time
}

func (m *slashMenu) update(c *composer) {
	m.items = nil
	m.selected, m.first = 0, 0
	query := strings.TrimLeft(string(c.text), " \t\r\n")
	name, arg, hasArg := strings.Cut(query, " ")
	if name != "/theme" || !hasArg {
		m.themeRows = nil
	}
	m.command = ""
	m.moreArguments = false
	m.suffix, m.suffixVisible = "", false
	if !strings.HasPrefix(query, "/") {
		prefix := query[strings.LastIndexAny(query, " \t\r\n")+1:]
		if c.cursor != len(c.text) || len(prefix) < 2 || prefix[0] != '/' {
			m.dismissed = false
			return
		}
		if !m.dismissed {
			for _, item := range slashCommands {
				if item.name == "/mods" && !c.mods {
					continue
				}
				if suffix, ok := strings.CutPrefix(item.name, prefix); ok && suffix != "" {
					m.suffix = suffix
					break
				}
			}
		}
		return
	}
	if hasArg && !(name == "/mods" && c.mods) && name != "/hook" && name != "/permissions" && name != "/mcp" && name != "/allowlist" && name != "/copy" && name != "/theme" && name != "/sound" {
		m.dismissed = false
		return
	}
	if m.dismissed || c.cursor != len(c.text) {
		return
	}
	if hasArg {
		m.command = name
		if name == "/theme" && c.themeOptions != nil {
			filter := strings.ToLower(strings.TrimSpace(arg))
			if m.themeRows == nil {
				m.themeRows = c.themeOptions()
			}
			for _, item := range m.themeRows {
				if filter == "" && (item.name == "dark" || item.name == "light") {
					continue
				}
				if strings.HasPrefix(strings.ToLower(item.name), filter) {
					if strings.EqualFold(item.name, filter) {
						m.selected = len(m.items)
					}
					m.items = append(m.items, item)
				}
			}
		} else if name == "/copy" {
			if c.copyReplies == nil {
				return
			}
			replies := c.copyReplies()
			if m.copyLabels == nil || !slices.Equal(replies, m.copySource) {
				m.copySource = replies
				m.copyLabels = nil
				for _, item := range copyTargets(replies) {
					m.copyLabels = append(m.copyLabels, item.name)
				}
			}
			filter := strings.ToLower(strings.TrimSpace(arg))
			direct := slices.ContainsFunc(m.copyLabels, func(label string) bool { return strings.Contains(label, filter) })
			for _, label := range m.copyLabels {
				if strings.Contains(label, filter) || !direct && modelMatch(label, filter) > 0 {
					if label == filter {
						m.selected = len(m.items)
					}
					m.items = append(m.items, slashCommand{name: label})
				}
			}
		} else {
			m.arguments(strings.TrimLeft(arg, " "), c.loadServers)
		}
		return
	}
	for _, command := range slashCommands {
		if command.name == "/mods" && !c.mods {
			continue
		}
		command.rank = modelMatch(command.name[1:], query[1:])
		if command.rank > 0 {
			m.items = append(m.items, command)
		}
	}
	slices.SortStableFunc(m.items, func(a, b slashCommand) int { return cmp.Compare(b.rank, a.rank) })
}

var mcpVerbs = []slashCommand{
	{name: "list", description: "List configured servers"},
	{name: "show", description: "Connect to a server and list its tools"},
	{name: "add", description: "Add a server"},
	{name: "remove", description: "Remove a server"},
	{name: "approve", description: "Approve a project server"},
	{name: "reject", description: "Reject a project server"},
}

func (m *slashMenu) arguments(query string, load func() []mcp.Server) {
	if m.command == "/mods" || m.command == "/hook" {
		verbs := []string{"list", "show", "add", "update", "enable", "disable", "remove"}
		if m.command == "/hook" {
			verbs = []string{"list", "show", "enable", "disable", "trust", "untrust", "test"}
		}
		for _, verb := range verbs {
			if strings.HasPrefix(verb, strings.ToLower(query)) {
				m.items = append(m.items, slashCommand{name: verb})
			}
		}
		return
	}
	if m.command == "/allowlist" {
		m.allowlistArguments(query)
		return
	}
	if m.command == "/permissions" || m.command == "/sound" {
		options := []string{"ask", "auto", "full-access", "reset"}
		if m.command == "/sound" {
			options = []string{"on", "off", "max"}
		}
		for _, mode := range options {
			if strings.HasPrefix(mode, strings.ToLower(strings.TrimSpace(query))) {
				m.items = append(m.items, slashCommand{name: mode})
			}
		}
		return
	}
	verb, target, hasTarget := strings.Cut(query, " ")
	verb = strings.ToLower(verb)
	if !hasTarget {
		for _, item := range mcpVerbs {
			if strings.HasPrefix(item.name, verb) {
				m.items = append(m.items, item)
			}
		}
		return
	}
	if load == nil || strings.ContainsAny(target, " \t") || strings.HasPrefix(target, "-") {
		return
	}
	switch verb {
	case "show", "remove", "approve", "reject":
	default:
		return
	}
	if time.Since(m.loaded) >= 500*time.Millisecond {
		m.servers = load()
		m.loaded = time.Now()
	}
	for _, server := range m.servers {
		if (verb == "approve" || verb == "reject") && server.Source != "project" {
			continue
		}
		if strings.HasPrefix(server.Name, "-") || modelMatch(server.Name, target) == 0 {
			continue
		}
		if server.Name == target {
			m.selected = len(m.items)
		}
		m.items = append(m.items, slashCommand{name: verb + " " + server.Name, description: server.Status})
	}
}

func (m *slashMenu) rows(width, height int, palette syntax.Palette) []string {
	count := min(5, len(m.items), height-3)
	if count < 1 || width < 1 {
		return nil
	}
	m.first = min(m.first, m.selected, len(m.items)-count)
	m.first = max(m.first, m.selected-count+1)
	heading := "commands"
	if m.command != "" {
		heading = m.command
	}
	rows := []string{heading}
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
	selected := 1 + m.selected - m.first
	rows[selected] = palette.Paint("selected_completion", rows[selected])
	return rows
}

func (c *composer) slashKey(k key) bool {
	m := &c.slash
	if m.suffixVisible {
		switch k {
		case 27:
			m.dismissed = true
			m.suffix, m.suffixVisible = "", false
			return true
		case right, '\t':
			suffix := []rune(m.suffix)
			c.replaceText(c.cursor, c.cursor, suffix, c.cursor+len(suffix))
			m.update(c)
			return true
		}
	}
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
		if m.command != "" {
			command = m.command + " " + command
		}
		if k == '\t' {
			if m.moreArguments || command == "/allowlist" {
				command += " "
			}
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
