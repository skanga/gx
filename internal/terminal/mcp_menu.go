package terminal

import (
	"cmp"
	"context"
	"fmt"
	"os"
	"slices"
	"strings"

	"gx/internal/gateway"
	"gx/internal/mcp"
	"gx/internal/syntax"
)

type mcpMenu struct {
	servers                []mcp.ServerCompletion
	listFilter, toolFilter composer
	listIndex, detailIndex int
	open                   *mcp.ServerCompletion
	detail                 *mcp.ServerDetails
	confirm, notice        string
	answerNo               bool
	scroll                 int
}

func attention(s mcp.ServerCompletion) bool {
	return s.Description == "waiting for approval" || s.Description == "failed" || strings.HasPrefix(s.Description, "needs ") || strings.HasPrefix(s.Description, "can't use ")
}

func (m *mcpMenu) refresh(rows []mcp.ServerCompletion) {
	var name string
	if len(m.servers) > 0 {
		name = m.servers[m.listIndex].Name
	}
	query := string(m.listFilter.text)
	var servers menuFilter[mcp.ServerCompletion]
	for _, server := range rows {
		servers.add(server, query, 1, server.Name)
	}
	m.servers = servers.rows
	slices.SortFunc(m.servers, func(a, b mcp.ServerCompletion) int {
		if attention(a) != attention(b) {
			if attention(a) {
				return 1
			}
			return -1
		}
		return cmp.Compare(a.Name, b.Name)
	})
	m.listIndex = max(0, min(m.listIndex, len(m.servers)-1))
	for i, s := range m.servers {
		if s.Name == name {
			m.listIndex = i
			break
		}
	}
}

func (m *mcpMenu) update(rows []mcp.ServerCompletion) bool {
	m.refresh(rows)
	if m.open == nil {
		return true
	}
	for _, s := range rows {
		if s.SameDefinition(*m.open) {
			m.open.Description = s.Description
			return true
		}
	}
	m.confirm = ""
	m.back()
	m.notice = "Server configuration changed. Select a server again."
	return false
}

type mcpMenuEntry struct{ label, description, verb string }

func (m *mcpMenu) entries() []mcpMenuEntry {
	if m.detail == nil {
		return nil
	}
	d := m.detail
	var rows []mcpMenuEntry
	add := func(label, verb string) {
		rows = append(rows, mcpMenuEntry{label, "/mcp " + verb + " " + d.CommandName(), verb})
	}
	if d.Status == "needs_login" {
		add("Log in", "login")
	}
	if d.SignedIn {
		add("Log out", "logout")
	}
	if d.Source == "project" {
		if d.Status == "waiting_for_approval" || d.Status == "rejected" {
			add("Approve", "approve")
		}
		if d.Status != "rejected" {
			add("Reject", "reject")
		}
	}
	if d.Source != "mod" {
		add("Remove", "remove")
	}
	query := string(m.toolFilter.text)
	var tools menuFilter[mcpMenuEntry]
	for _, tool := range d.Tools {
		tools.add(mcpMenuEntry{tool.Name, tool.Description, ""}, query, 1, tool.Name, tool.Description)
	}
	return append(rows, tools.rows...)
}

func (m *mcpMenu) back() bool {
	if m.confirm != "" {
		m.confirm = ""
		return false
	}
	if m.open == nil {
		return true
	}
	m.open = nil
	m.detail = nil
	m.notice = ""
	m.toolFilter.clear()
	m.detailIndex = 0
	return false
}

func (m *mcpMenu) edit(ev inputEvent, load func() []mcp.ServerCompletion) {
	if m.confirm != "" {
		switch ev.key {
		case up:
			m.scroll--
		case down:
			m.scroll++
		case pageUp:
			m.scroll -= 10
		case pageDown:
			m.scroll += 10
		}
		if ev.key == left || ev.key == right || ev.key == '\t' {
			m.answerNo = !m.answerNo
		}
		return
	}
	index, count, query := &m.listIndex, len(m.servers), &m.listFilter
	if m.open != nil {
		index, count, query = &m.detailIndex, len(m.entries()), &m.toolFilter
	}
	if step := verticalDelta(ev.key, ev.pageRows); step != 0 {
		delta := 1
		if step < 0 {
			delta = -1
		}
		if count > 0 {
			*index = (*index + delta + count) % count
		}
		return
	}
	if ev.pasted {
		query.insertPaste(strings.Join(strings.Fields(ev.line), " "), false)
	} else {
		query.edit(ev.key)
	}
	if m.open == nil {
		m.refresh(load())
	}
	*index = 0
}

func (m *mcpMenu) enter(t *Terminal, ctx context.Context, load func() []mcp.ServerCompletion, inspect func(mcp.ServerCompletion), auth func(string, mcp.ServerCompletion)) {
	if m.open == nil {
		if len(m.servers) > 0 {
			inspect(m.servers[m.listIndex])
		}
		return
	}
	if m.confirm == "" {
		entries := m.entries()
		if m.detailIndex < len(entries) {
			verb := entries[m.detailIndex].verb
			if verb == "login" || verb == "logout" {
				auth(verb, *m.open)
				return
			}
			m.confirm = verb
			m.answerNo = false
			m.scroll = 0
		}
		return
	}
	verb, selected := m.confirm, *m.open
	m.confirm = ""
	if m.answerNo {
		return
	}
	args := []string{verb, selected.Name}
	if verb == "remove" {
		scope := "--project"
		if selected.Source == "profile" {
			scope = "--global"
		}
		args = []string{verb, scope, selected.Name}
	}
	cwd, err := os.Getwd()
	var output strings.Builder
	if err == nil {
		err = t.Agent.MCP.ShellCommand(ctx, t.Agent.Profile, cwd, args, &output, &output)
	}
	if err != nil {
		m.notice = err.Error()
		return
	}
	m.back()
	m.refresh(load())
	m.notice = strings.TrimSpace(output.String())
	if verb != "remove" && len(m.servers) > 0 && m.servers[m.listIndex].Name == selected.Name {
		inspect(m.servers[m.listIndex])
	}
}

func (m *mcpMenu) render(width, height int, palette syntax.Palette) []string {
	var body []string
	selected := -1
	add := func(text string, picked bool) {
		mark := "  "
		if picked {
			mark = "❯ "
			selected = len(body)
		}
		body = append(body, mark+gateway.SafeLine(text))
	}
	title, hint, query := "MCP servers", "↑↓ navigate     enter open     esc close", string(m.listFilter.text)
	if m.open == nil {
		heading := false
		for i, s := range m.servers {
			if !heading && attention(s) {
				body = append(body, "  Needs attention")
				heading = true
			}
			label := fmt.Sprintf("%-18s  %s", s.Name, s.Description)
			if width >= 64 {
				source := s.Source
				if s.Mod != "" {
					source = "mod " + s.Mod
				}
				label = fmt.Sprintf("%-18s  %-28s  %s", s.Name, s.Description, source)
			}
			add(label, i == m.listIndex)
		}
		if len(m.servers) == 0 {
			if query != "" {
				add("No matching servers.", false)
			} else {
				add("no MCP servers.", false)
				add("add one with /mcp add NAME URL or /mcp add NAME -- COMMAND.", false)
			}
		}
	} else {
		title = m.open.Name
		query = string(m.toolFilter.text)
		hint = "↑↓ navigate     enter run     esc back"
		d := m.detail
		if d == nil {
			if m.notice == "" {
				add("Loading tools…", false)
			}
		} else {
			target := d.URL
			if d.Command != nil {
				target = d.Command
			}
			if m.confirm != "" {
				query = ""
				hint = "↑↓ scroll     ←→ choose     enter confirm     esc cancel"
				add(fmt.Sprintf("%s %s?", strings.ToUpper(m.confirm[:1])+m.confirm[1:], d.Name), false)
				if target != nil {
					for _, part := range wrapRows(gateway.SafeLine(*target), max(1, width-3)) {
						add(part, false)
					}
				}
				add("file      "+d.File, false)
				if m.confirm == "remove" && d.SignedIn {
					add("Its saved login is deleted too.", false)
				}
				if m.answerNo {
					add("yes    [no]", false)
				} else {
					add("[yes]    no", false)
				}
			} else {
				if target != nil {
					add(d.Transport+"      "+*target, false)
				}
				add("file      "+d.File, false)
				status := m.open.Description
				if d.Status == "needs_login" {
					status = "needs login"
				} else if d.Status == "failed" {
					status = "failed"
				}
				add("status    "+status, false)
				if d.Version != nil {
					add("protocol  "+*d.Version, false)
				}
				if d.Error != nil {
					add(*d.Error, false)
				}
				if d.ToolsError != nil {
					add("tool list  "+*d.ToolsError, false)
				}
				if d.ToolsLeftOut != nil {
					add(fmt.Sprintf("left out  %d: %s", d.ToolsLeftOut.Count, d.ToolsLeftOut.Reason), false)
				}
				tools := false
				for i, row := range m.entries() {
					if i == m.detailIndex && row.verb == "" {
						hint = "↑↓ navigate     esc back"
					}
					if row.verb == "" && !tools {
						body = append(body, "  Tools")
						tools = true
					}
					add(fmt.Sprintf("%-16s  %s", row.label, row.description), i == m.detailIndex)
				}
				if !tools {
					switch {
					case query != "":
						add("No matching tools.", false)
					case d.Status == "waiting_for_approval":
						add("Tools need project approval.", false)
					case d.Status == "ready":
						add("No tools.", false)
					}
				}
			}
		}
	}
	if m.notice != "" {
		add(m.notice, false)
	}
	window := max(1, min(height-4, 20))
	first := max(0, min(selected-window+1, len(body)-window))
	if m.confirm != "" {
		m.scroll = max(0, min(m.scroll, len(body)-window))
		first = m.scroll
	}
	lines := []string{gateway.SafeLine(title)}
	lines = append(lines, body[first:min(len(body), first+window)]...)
	lines = append(lines, hint)
	if m.confirm == "" {
		lines = append(lines, "> "+gateway.SafeLine(query))
	}
	clipPanelLines(lines, max(1, width-1))
	paintPickerRows(lines[1:1+min(len(body)-first, window)], selected-first, palette)
	return lines
}

func (t *Terminal) drawMCPMenu(m *mcpMenu) {
	w, h, err := t.size()
	if err != nil || w < 2 || h < 4 {
		w, h = 80, 24
	}
	lines := m.render(w, h, t.currentPalette(t.colorEnabled()))
	t.drawPanelAt(lines, len(lines)-1, 0, w, h)
}
