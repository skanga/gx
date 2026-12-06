package terminal

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"

	"gx/internal/model"
	"gx/internal/session"
	"gx/internal/workspace"
)

type toolCount struct {
	n              int
	first          string
	different      bool
	added, removed int
}

type toolGroup struct {
	counts      map[string]*toolCount
	order       []string
	failed, ran bool
	rows        []string
	published   bool
	entry       int
	lastKey     string
	repeats     int
	lastEdit    session.EditSummary
}

func (g *toolGroup) add(c model.Call, status, result string, e *session.EditSummary) {
	if g.counts == nil {
		g.counts = make(map[string]*toolCount)
	}
	count := g.counts[c.Name]
	if count == nil {
		count = &toolCount{}
		g.counts[c.Name] = count
		g.order = append(g.order, c.Name)
	}
	var args struct{ Path, Pattern, Query string }
	_ = json.Unmarshal([]byte(c.Arguments), &args)
	label := args.Path
	var diagnostic, exitLabel string
	failed := status != "completed"
	if c.Name == "shell" {
		run, _ := workspace.ParseShellRun(c.Arguments)
		label = run.Command
		var outcome struct {
			ExitCode      *int `json:"exit_code"`
			Signal        int
			Error, Output string
		}
		if json.Unmarshal([]byte(result), &outcome) == nil {
			failed = failed || outcome.ExitCode != nil && *outcome.ExitCode != 0 || outcome.Signal != 0 || outcome.Error != ""
			g.ran = g.ran || outcome.ExitCode != nil
			if failed {
				if outcome.ExitCode != nil {
					exitLabel = fmt.Sprintf("Exited %d ", *outcome.ExitCode)
				} else if outcome.Signal != 0 {
					exitLabel = fmt.Sprintf("Signal %d ", outcome.Signal)
				}
				diagnostic = outcome.Error
				if diagnostic == "" {
					diagnostic = commandDiagnostic(outcome.Output)
				}

			}
		}
	}
	if e != nil {
		count.added += e.Added
		count.removed += e.Removed
	}
	rawLabel := label
	label = statusLine(label, 100)
	if count.n == 0 {
		count.first = label
	} else if count.first != label {
		count.different = true
	}
	count.n++
	g.failed = g.failed || failed
	row := toolRowLabel(c.Name, label, args.Pattern, args.Query, e)
	if failed {
		if diagnostic == "" && exitLabel == "" {
			diagnostic = statusLine(result, 150)
		}
		if c.Name == "shell" {
			if exitLabel == "" {
				exitLabel = "Couldn't run "
			}
			row = exitLabel + label
		} else {
			row = "Failed: " + row
		}
		if diagnostic != "" {
			row += " · " + statusLine(diagnostic, 150)
		}
	}
	// A run of equivalent calls has one row, with its accumulated counts.
	var key, unit, base string
	switch c.Name {
	case "shell":
		words := strings.Fields(rawLabel)
		if len(words) >= 2 && !strings.ContainsAny(rawLabel, ";&|<>\n\"'\\$`") && !strings.HasPrefix(words[1], "-") {
			switch words[0] {
			case "sh", "bash", "zsh":
				key = strings.Join(words[:2], " ")
				base = "Ran " + statusLine(key, 100)
				unit = "calls"
			}
		}
	case "read_file":
		if rawLabel != "" {
			key = filepath.Clean(rawLabel)
			base = row
			unit = "parts"
		}
	case "edit_file", "write_file":
		if e != nil {
			key = e.Path
			unit = "edits"
			if c.Name == "write_file" {
				unit = "writes"
			}
		}
	}
	if failed {
		key = ""
	}
	if key != "" {
		key = c.Name + " " + key
	}
	if key != "" && key == g.lastKey {
		g.repeats++
		if e != nil {
			g.lastEdit.Added += e.Added
			g.lastEdit.Removed += e.Removed
			base = toolRowLabel(c.Name, label, "", "", &g.lastEdit)
		}
		g.rows[len(g.rows)-1] = fmt.Sprintf("%s · %d %s", base, g.repeats, unit)
	} else {
		g.rows = append(g.rows, row)
		g.repeats = 1
		if e != nil {
			g.lastEdit = *e
		}
	}
	g.lastKey = key
}

func (g toolGroup) header(collapsed bool) string {
	if len(g.order) == 0 {
		return ""
	}
	names := []string{}
	for _, name := range []string{"edit_file", "write_file", "shell", "read_file"} {
		if g.counts[name] != nil {
			names = append(names, name)
		}
	}
	for _, name := range g.order {
		switch name {
		case "edit_file", "write_file", "shell", "read_file":
		default:
			names = append(names, name)
		}
	}
	var parts []string
	for i, name := range names {
		if i == 3 {
			parts = append(parts, "and more")
			break
		}
		c := g.counts[name]
		file := "a file"
		if c.different {
			file = "files"
		} else if len(names) == 1 && c.first != "" {
			file = c.first
		}
		var part string
		switch name {
		case "edit_file", "write_file":
			verb := "edited"
			if name == "write_file" {
				verb = "wrote"
			}
			part = verb + " " + file
			if collapsed && c.added+c.removed > 0 {
				part += fmt.Sprintf(" +%d -%d", c.added, c.removed)
			}
		case "read_file":
			part = "read " + file
			if len(names) == 1 && !c.different && c.n > 1 {
				part += fmt.Sprintf(" · %d parts", c.n)
			}
		case "shell":
			part = "ran a command"
			if c.n > 1 {
				part = "ran commands"
			} else if len(names) == 1 && c.first != "" {
				part = "ran " + c.first
			}
		case "search", "grep_files", "glob_files":
			part = "searched"
		case "list_files":
			part = "listed files"
		default:
			part = "used " + statusLine(name, 80)
		}
		parts = append(parts, part)
	}
	row := strings.Join(parts, ", ")
	row = strings.ToUpper(row[:1]) + row[1:]
	if g.failed {
		row += " ✗"
	} else if g.ran {
		row += " ✓"
	}
	return "● " + row + "\n"
}

func commandDiagnostic(output string) string {
	var fallback string
	for _, line := range strings.Split(output, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if fallback == "" {
			fallback = line
		}
		if strings.HasPrefix(line, "--- FAIL") || strings.HasPrefix(line, "FAIL") {
			continue
		}
		return line
	}
	return fallback
}

func toolRowLabel(name, path, pattern, query string, e *session.EditSummary) string {
	file := "a file"
	if path != "" {
		file = statusLine(filepath.Base(path), 100)
	}
	switch name {
	case "shell":
		return strings.TrimSpace("Ran " + statusLine(path, 100))
	case "read_file":
		return "Read " + file
	case "edit_file", "write_file":
		verb := "Edited"
		if name == "write_file" {
			verb = "Wrote"
		}
		row := verb + " " + file
		if e != nil {
			var counts []string
			if e.Added > 0 {
				counts = append(counts, fmt.Sprintf("+%d", e.Added))
			}
			if e.Removed > 0 {
				counts = append(counts, fmt.Sprintf("-%d", e.Removed))
			}
			if len(counts) > 0 {
				row += " " + strings.Join(counts, "/")
			}
		}
		return row
	case "search", "glob_files", "grep_files":
		if pattern == "" {
			pattern = query
		}
		return strings.TrimSpace("Searched " + statusLine(pattern, 100))
	case "list_files":
		return "Listed files"
	default:
		return "Used " + statusLine(name, 80)
	}
}

func (t *Terminal) groupsTool(c model.Call) bool {
	if t.collapseTools {
		return true
	}
	if !t.raw {
		return false
	}
	switch c.Name {
	case "shell":
		sh, err := workspace.ParseShellRun(c.Arguments)
		return err == nil && sh.Action == "run"
	case "read_file", "edit_file", "write_file", "search", "grep_files", "glob_files", "list_files":
		return true
	}
	return false
}

func (g toolGroup) text(collapsed bool) string {
	if collapsed || len(g.rows) == 0 {
		return g.header(collapsed)
	}
	if len(g.rows) == 1 {
		mark := ""
		if g.ran && !g.failed {
			mark = " ✓"
		}
		return "● " + g.rows[0] + mark + "\n"
	}
	var out strings.Builder
	out.WriteString(g.header(false))
	for i, row := range g.rows {
		branch := "├ "
		if i == len(g.rows)-1 {
			branch = "└ "
		}
		out.WriteString(branch + row + "\n")
	}
	return out.String()
}

func (t *Terminal) observeTool(c model.Call, status, result string, edit *session.EditSummary, live bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if c.Name == "ask_user_question" {
		t.flushGroupLocked()
		return
	}
	if status == "started" {
		if live && t.raw && !t.collapseTools {
			var args struct{ Path string }
			_ = json.Unmarshal([]byte(c.Arguments), &args)
			if c.Name == "shell" {
				sh, _ := workspace.ParseShellRun(c.Arguments)
				args.Path = sh.Command
			}
			t.progress.phase = "Running " + statusLine(c.Name+" "+args.Path, 100)
			t.paintTurnProgressLocked()
		}
		return
	}
	t.group.add(c, status, result, edit)
	if live && t.raw && !t.collapseTools && !t.viewerOpen {
		t.publishGroupLocked()
	}
}

func (t *Terminal) publishGroupLocked() {
	row := t.group.text(t.collapseTools)
	if row == "" {
		return
	}
	if t.group.published {
		d := &t.display
		above := t.frameAbove
		rows := strings.Count(t.frame, "\n") + 1
		repainted := t.repaintTranscriptLocked(d.width, d.height, rows, func() {
			d.entries[t.group.entry].shown = row
		})
		if repainted && t.frame != "" {
			fmt.Fprint(t.Out, t.frame)
			t.frameAbove = above
		}
	} else {
		if t.raw {
			t.group.entry = len(t.display.entries)
			t.display.append(row, nil)
		}
		t.printLocked(row)
	}
	t.group.published = true
}

func (t *Terminal) flushGroup() {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.flushGroupLocked()
}

func (t *Terminal) flushGroupLocked() {
	if !t.group.published {
		t.publishGroupLocked()
	}
	t.group = toolGroup{}
}
