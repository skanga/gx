package terminal

import (
	"cmp"
	"fmt"
	"slices"
	"strings"

	"github.com/rivo/uniseg"
)

var helpGroups = []struct {
	label, commands string
}{
	{"General", "/help /clear /status /version /quit"},
	{"Session", "/new /reset /resume /launch /close /agents /rename /fork /undo /copy /diff /compact"},
	{"Account", "/login /logout /provider /stats /usage /credits"},
	{"Model", "/model /effort /fast /ultrafast"},
	{"Appearance", "/settings /statusline /theme /sound"},
	{"Security", "/permissions /allowlist /mode"},
	{"Workspace", "/workspace /shell /sandbox"},
	{"Media", "/image /images /paste"},
	{"Agents", ""},
	{"Extensions", "/mcp /hook /mods /skills /trust"},
	{"Product", "/feedback /trace"},
}

type helpEntry struct {
	slashCommand
	group int
}

type commandHelp struct {
	all, matches              []helpEntry
	query                     composer
	category, selected, first int
	overDraft                 bool
}

func openCommandHelp(mods, overDraft bool) *commandHelp {
	p := &commandHelp{overDraft: overDraft}
	byName := make(map[string]slashCommand, len(slashCommands))
	for _, cmd := range slashCommands {
		byName[cmd.name] = cmd
	}
	for i, group := range helpGroups {
		for _, name := range strings.Fields(group.commands) {
			if name == "/mods" && !mods {
				continue
			}
			if cmd, ok := byName[name]; ok {
				p.all = append(p.all, helpEntry{cmd, i + 1})
			}
		}
	}
	p.filter()
	return p
}

func (p *commandHelp) filter() {
	p.matches = p.matches[:0]
	q := strings.ToLower(strings.TrimSpace(string(p.query.text)))
	for _, entry := range p.all {
		if p.category != 0 && p.category != entry.group {
			continue
		}
		if q != "" {
			entry.rank = modelMatch(entry.name, q)
			text := strings.ToLower(entry.usage + " " + entry.description + " " + helpGroups[entry.group-1].label)
			if alias := slashAliases[entry.name]; alias != "" {
				entry.rank = max(entry.rank, modelMatch(alias, q))
				text += " " + alias
			}
			if entry.rank == 0 {
				match := true
				for _, word := range strings.Fields(q) {
					if !strings.Contains(text, word) {
						match = false
						break
					}
				}
				if !match {
					continue
				}
			}
		}
		p.matches = append(p.matches, entry)
	}
	slices.SortStableFunc(p.matches, func(a, b helpEntry) int { return cmp.Compare(b.rank, a.rank) })
	p.selected, p.first = 0, 0
}

func (p *commandHelp) edit(ev inputEvent) {
	n := len(p.matches)
	switch {
	case ev.pasted:
		p.query.insertPaste(strings.Join(strings.Fields(ev.line), " "), false)
	case ev.key == '\t' || ev.key == backTab:
		delta := 1
		if ev.key == backTab {
			delta = -1
		}
		p.category = (p.category + delta + len(helpGroups) + 1) % (len(helpGroups) + 1)
	case verticalDelta(ev.key, ev.pageRows) != 0:
		p.selected = wrapSelection(p.selected, verticalDelta(ev.key, ev.pageRows), n)
		return
	default:
		p.query.edit(ev.key)
	}
	p.filter()
}

// selection returns a command to run or an argument-taking command to put in the draft.
func (p *commandHelp) selection() (name string, stage bool) {
	query := string(p.query.text)
	for _, cmd := range p.all {
		if cmd.name == canonicalSlashName(query) {
			return query, false
		}
	}
	if len(p.matches) == 0 {
		return "", false
	}
	entry := p.matches[p.selected]
	return entry.name, entry.takesArguments()
}

func (entry slashCommand) takesArguments() bool {
	switch entry.name {
	case "/resume", "/fork":
		return false
	case "/allowlist", "/mods", "/skills", "/settings":
		return true
	}
	return strings.Contains(entry.usage, " ")
}

func (p *commandHelp) header(width int) string {
	tabs := []string{"All"}
	for _, g := range helpGroups {
		tabs = append(tabs, g.label)
	}
	tabs[p.category] = "[" + tabs[p.category] + "]"
	title := fmt.Sprintf("Commands %d  ", len(p.matches))
	full := title + strings.Join(tabs, "  ")
	if uniseg.StringWidth(full) <= width {
		return full
	}
	// Keep the active tab visible even when only the first few tabs fit.
	for n := len(tabs) - 1; n > 0; n-- {
		row := title + strings.Join(tabs[:n], "  ") + "  …"
		if p.category >= n {
			row += "  " + tabs[p.category]
		}
		if uniseg.StringWidth(row) <= width {
			return row
		}
	}
	if row := title + tabs[p.category]; uniseg.StringWidth(row) <= width {
		return row
	}
	return clipPanelText(tabs[p.category], width)
}

func (t *Terminal) drawHelp(p *commandHelp) {
	w, h, err := t.size()
	if err != nil || w < 2 || h < 4 {
		w, h = 80, 24
	}
	lines := []string{p.header(w)}
	count := min(len(p.matches), 20, max(1, h-5))
	p.first = max(0, min(p.first, p.selected))
	if count > 0 && p.selected >= p.first+count {
		p.first = max(0, p.selected-count+1)
	}
	for i, row := range p.matches[p.first : p.first+count] {
		mark := "  "
		if i+p.first == p.selected {
			mark = "> "
		}
		lines = append(lines, fmt.Sprintf("%s%-14s %s", mark, row.name, row.description))
	}
	if count == 0 {
		lines = append(lines, "No commands found.")
	}
	lines = append(lines, "↑↓ navigate   tab category   enter open   esc close")
	clipPanelLines(lines[1:], w-1)
	q, back := p.query.viewport(max(0, w-3))
	lines = append(lines, "> "+q)
	t.drawPanelAt(lines, len(lines)-1, min(w-1, 2+uniseg.StringWidth(q)-back), w, h)
}
