package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"gx/internal/model"
	"gx/internal/workspace"

	"github.com/charmbracelet/x/term"
	"github.com/rivo/uniseg"
)

// Rows are grouped only until the next assistant text or approval prompt.
type askToolRow struct {
	key, kind, label, status string
	count                    int
}
type askToolGroup struct{ calls []askToolRow }

// Retain individual outcomes: a failed repeat must not overwrite the prior
// successful call. Aggregate only for display.
func (g *askToolGroup) rows() []askToolRow {
	var rows []askToolRow
	var paths []string
	for _, call := range g.calls {
		merged := false
		for i, r := range rows {
			if r.kind != call.kind || r.status != "completed" || (call.status != "completed" && call.status != "started") {
				continue
			}
			if r.key != call.key && r.kind != "read" {
				continue
			}
			rows[i].count++
			rows[i].label, rows[i].status = call.label, call.status
			merged = true
			break
		}
		if !merged {
			rows = append(rows, call)
		}
		if call.kind == "read" && (call.status == "started" || call.status == "completed") {
			if i := slices.Index(paths, call.key); i >= 0 {
				paths = slices.Delete(paths, i, i+1)
			}
			paths = append(paths, call.key)
		}
	}
	if len(paths) > 1 {
		names := make([]string, 0, len(paths))
		for _, path := range paths {
			names = append(names, filepath.Base(path))
		}
		for i, r := range rows {
			if r.kind == "read" && (r.status == "started" || r.status == "completed") {
				rows[i].label = "Reading " + strings.Join(names, ", ")
				rows[i].count = 1
				break
			}
		}
	}
	return rows
}

func (r askToolRow) text() string {
	if r.count > 1 {
		return fmt.Sprintf("%s · %d calls", r.label, r.count)
	}
	return r.label
}

func (g *askToolGroup) text() string {
	rows := g.rows()
	if len(rows) == 1 {
		return "● " + rows[0].text()
	}
	var kinds []string
	counts := map[string]int{}
	failed := 0
	commandOK := false
	for _, r := range g.calls {
		if counts[r.kind] == 0 {
			kinds = append(kinds, r.kind)
		}
		counts[r.kind]++
		if r.status != "started" && r.status != "completed" {
			failed++
		}
		if r.kind == "command" && r.status == "completed" {
			commandOK = true
		}
	}
	var names []string
	for _, kind := range kinds {
		switch kind {
		case "command":
			if counts[kind] == 1 {
				names = append(names, "ran a command")
			} else {
				names = append(names, "ran commands")
			}
		case "session": // Interactions describe a command already counted by its launch.
			if counts["command"] == 0 {
				names = append(names, "used a shell session")
			}
		case "read":
			if counts[kind] == 1 {
				names = append(names, "read a file")
			} else {
				names = append(names, "read files")
			}
		case "search":
			names = append(names, "searched")
		case "edit":
			names = append(names, "edited files")
		default:
			names = append(names, "used tools")
		}
	}
	title := strings.Join(names, ", ")
	var out strings.Builder
	out.WriteString("● " + strings.ToUpper(title[:1]) + title[1:])
	if commandOK {
		out.WriteString(" ✓")
	}
	if failed > 0 {
		fmt.Fprintf(&out, " · %d failed", failed)
	}
	for i, r := range rows {
		if i == len(rows)-1 {
			out.WriteString("\n└ ")
		} else {
			out.WriteString("\n├ ")
		}
		out.WriteString(r.text())
	}
	return out.String()
}

func (t *askTerminal) tool(call model.Call, target, status, result string) {
	label := askToolLabel(call.Name, target)
	kind, key := "other", call.Name+":"+label

	switch call.Name {
	case "shell":
		sh, _ := workspace.ParseShellRun(call.Arguments)
		kind = "command"
		if sh.Action == "run" {
			label = askToolLabel("shell", sh.Command)
			key = label
		}
		if sh.Action == "interact" || sh.Action == "stop" {
			kind, key = "session", sh.SessionID
			program := t.programs[sh.SessionID]
			if program == "" {
				program = "shell session"
			}
			label = "Checking " + program
			if sh.Action == "stop" {
				label = "Stopping " + program
			}
		}
	case "read_file":
		kind, key = "read", printableSetting(target)
	case "search", "grep_files", "glob_files", "list_files":
		kind = "search"
	case "write_file", "edit_file":
		kind = "edit"
	}
	if status == "completed" && kind == "command" {
		var shell struct {
			State     string
			SessionID string `json:"session_id"`
			ExitCode  int    `json:"exit_code"`
		}
		if json.Unmarshal([]byte(result), &shell) == nil {
			if shell.State == "running" && shell.SessionID != "" {
				if t.programs == nil {
					t.programs = map[string]string{}
				}
				t.programs[shell.SessionID] = strings.TrimPrefix(label, "Running ")
				key = shell.SessionID
				label = "Still running: " + label
			} else if shell.ExitCode != 0 {
				status = "error"
				label = fmt.Sprintf("Failed: %s: exit %d", label, shell.ExitCode)
			}
		}
	} else if status != "started" && status != "completed" {
		label = "Failed: " + label
		if call.Name == "read_file" && strings.HasSuffix(result, ": no such file or directory") {
			label += ": Path not found: " + printableSetting(target)
		} else if call.Name == "read_file" {
			line, _, _ := strings.Cut(result, "\n")
			label += ": " + printableSetting(line)
		} else {
			label += " · " + printableSetting(status)
		}
	}
	// An outside approval prompt has already committed the starting row.
	if status == "completed" && len(t.group.calls) == 0 {
		return
	}
	if status == "started" || len(t.group.calls) == 0 {
		t.finishRequest()
		t.group.calls = append(t.group.calls, askToolRow{kind: kind, count: 1})
	}
	row := &t.group.calls[len(t.group.calls)-1]
	row.key, row.label, row.status = key, label, status
	text := t.group.text()
	if file, ok := t.out.(*os.File); ok {
		if width, height, err := term.GetSize(file.Fd()); err == nil && width > 0 && height > 1 {
			text = fitAskToolGroup(text, width, height-1)
		}
	}
	t.paintTools(text)
}

// Keep a row available for Thinking. When a large group fills the screen,
// keep its header and newest calls in the portion we can still repaint.
func fitAskToolGroup(text string, width, limit int) string {
	lines := strings.Split(text, "\n")
	if len(lines) > limit {
		tail := lines[len(lines)-limit+1:]
		lines = append(lines[:1], tail...)
		if limit > 2 {
			lines[1] = "├ …"
		}
	}
	for i, line := range lines {
		if uniseg.StringWidth(line) <= width {
			continue
		}
		g := uniseg.NewGraphemes(line)
		cols, end := 0, 0
		for g.Next() {
			cols += g.Width()
			if cols >= width {
				break
			}
			_, end = g.Positions()
		}
		lines[i] = line[:end] + "…"
	}
	return strings.Join(lines, "\n")
}

func (t *askTerminal) paintTools(text string) {
	if strings.HasPrefix(text, t.painted) {
		fmt.Fprint(t.out, text[len(t.painted):])
	} else if os.Getenv("TERM") == "dumb" {
		fmt.Fprint(t.out, "\n", text)
	} else {
		// Replace the changed suffix. Already committed transcript rows above
		// the group remain in native scrollback.
		oldLines, newLines := strings.Split(t.painted, "\n"), strings.Split(text, "\n")
		common := 0
		for common < min(len(oldLines), len(newLines))-1 && oldLines[common] == newLines[common] {
			common++
		}
		rows := 0
		w := t.columns()
		for _, line := range oldLines[common:] {
			cells := uniseg.NewGraphemes(line)
			col := 0
			rows++
			for cells.Next() {
				n := cells.Width()
				if col+n > w {
					rows++
					col = 0
				}
				col += n
			}
		}
		if rows > 1 {
			fmt.Fprintf(t.out, "\x1b[%dA", rows-1)
		}
		fmt.Fprint(t.out, "\r\x1b[J", strings.Join(newLines[common:], "\n"))
	}
	t.painted = text
}
