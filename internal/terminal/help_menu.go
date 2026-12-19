package terminal

import (
	"fmt"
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

// Alternate search terms keep fx tasks discoverable with gx's shorter labels.
var helpTerms = map[string]string{
	"/help":        "available slash commands",
	"/clear":       "fresh conversation while keeping managed processes",
	"/resume":      "resume a saved session",
	"/launch":      "start another instance on this host",
	"/close":       "close the instance on screen",
	"/agents":      "list the open agents and switch to one",
	"/login":       "choose the model provider and how it signs in",
	"/provider":    "choose the model provider and how it signs in",
	"/logout":      "sign out of a provider session",
	"/status":      "runtime configuration and the session ID",
	"/usage":       "provider's usage and spend",
	"/image":       "attach an image by path",
	"/images":      "manage pending image attachments",
	"/model":       "model and reasoning effort",
	"/effort":      "reasoning effort for the current model",
	"/permissions": "allowed to do",
	"/copy":        "named target from recent replies",
	"/trace":       "private diagnostic trace as JSONL",
	"/compact":     "summarize context into a fresh window",
	"/settings":    "browse and update settings",
	"/credits":     "gateway credits balance",
	"/fast":        "fast mode when supported",
	"/ultrafast":   "ultrafast mode when supported",
	"/statusline":  "toggle status line segments",
	"/theme":       "choose the color theme",
	"/workspace":   "additional workspace directories",
	"/shell":       "reload shell startup files for commands",
	"/trust":       "folder's hooks and .mcp.json servers",
	"/quit":        "exit the interactive shell",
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
	results := menuFilter[helpEntry]{rows: p.matches[:0]}
	q := string(p.query.text)
	for _, entry := range p.all {
		if p.category == 0 || p.category == entry.group {
			results.add(entry, q, 2, entry.name, slashAliases[entry.name], entry.usage, entry.description, helpTerms[entry.name], helpGroups[entry.group-1].label)
		}
	}
	p.matches = results.rows
	p.selected, p.first = 0, 0
}

func (p *commandHelp) edit(ev inputEvent) {
	n := len(p.matches)
	switch {
	case ev.pasted:
		if !p.query.editFilter(ev) {
			return
		}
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
		if !p.query.editFilter(ev) {
			return
		}
	}
	p.filter()
}

// selection returns a command to run or an argument-taking command to put in the draft.
func (p *commandHelp) selection() (name string, stage bool) {
	query := strings.TrimRight(string(p.query.text), " \t")
	nameToken := canonicalSlashName(query)
	for _, cmd := range p.all {
		if cmd.name == nameToken {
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
	lines, count, col := p.rows(w, h)
	paintPickerRows(lines[1:1+count], p.selected-p.first, t.currentPalette(t.colorEnabled()))
	t.drawPanelAt(lines, len(lines)-1, col, w, h)
}

func (p *commandHelp) rows(w, h int) ([]string, int, int) {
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
	return lines, count, min(w-1, 2+uniseg.StringWidth(q)-back)
}
