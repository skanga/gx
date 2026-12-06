package terminal

import (
	"encoding/json"
	"fmt"
	"strings"

	"gx/internal/model"
	"gx/internal/session"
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
	var args struct{ Path, Command string }
	_ = json.Unmarshal([]byte(c.Arguments), &args)
	label := args.Path
	if c.Name == "shell" {
		label = args.Command
		var outcome struct {
			ExitCode *int `json:"exit_code"`
			Signal   int
			Error    string
		}
		if json.Unmarshal([]byte(result), &outcome) == nil {
			g.failed = g.failed || outcome.ExitCode != nil && *outcome.ExitCode != 0 || outcome.Signal != 0 || outcome.Error != ""
			g.ran = g.ran || outcome.ExitCode != nil
		}
	}
	if e != nil {
		count.added += e.Added
		count.removed += e.Removed
	}
	label = statusLine(label, 100)
	if count.n == 0 {
		count.first = label
	} else if count.first != label {
		count.different = true
	}
	count.n++
	g.failed = g.failed || status != "completed"
}

func (g toolGroup) header() string {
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
			if c.added+c.removed > 0 {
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
		case "search":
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

func (t *Terminal) observeTool(c model.Call, status, result string, edit *session.EditSummary) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if c.Name == "ask_user_question" {
		t.flushGroupLocked()
		return
	}
	if status != "started" {
		t.group.add(c, status, result, edit)
	}
}

func (t *Terminal) flushGroup() {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.flushGroupLocked()
}

func (t *Terminal) flushGroupLocked() {
	row := t.group.header()
	if row == "" {
		return
	}
	t.group = toolGroup{}
	if t.raw {
		t.display.append(row, nil)
	}
	t.printLocked(row)
}
