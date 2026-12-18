package terminal

import (
	"fmt"
	"strings"

	"gx/internal/profile"
)

type workspaceChoice struct {
	label   string
	command string
}

type workspaceMenu struct {
	primary  string
	summary  string
	rows     []workspaceChoice
	selected int
}

func (t *Terminal) openWorkspaceMenu() (*workspaceMenu, error) {
	w := t.Agent.Workspace
	dirs, err := w.RefreshDirectories()
	if err != nil {
		return nil, err
	}
	m := &workspaceMenu{
		primary: w.LaunchDirectory,
		summary: fmt.Sprintf("Additional directories  %d / %d", len(dirs), profile.DirectoryLimit),
		rows:    []workspaceChoice{{"Add directory…", "/workspace add "}},
	}
	if w.DirectoryLaunch.SuppressSaved {
		m.summary += " · Saved roots suppressed"
	}
	hasSaved := false
	for _, dir := range dirs {
		state := "Inactive"
		if !dir.Available {
			state = "Unavailable"
		} else if dir.Active {
			state = "Active"
		}
		source := "Launch only"
		command := ""
		if dir.Saved {
			hasSaved = true
			source = "Saved"
			if dir.CommandLine {
				source = "Saved + launch"
			}
			command = "/workspace remove " + dir.Path
		}
		m.rows = append(m.rows, workspaceChoice{dir.Path + "  " + state + " · " + source, command})
	}
	if hasSaved {
		m.rows = append(m.rows, workspaceChoice{"Clear saved directories", "/workspace clear"})
	}
	return m, nil
}

func (m *workspaceMenu) move(delta int) {
	for {
		m.selected = (m.selected + delta + len(m.rows)) % len(m.rows)
		if m.rows[m.selected].command != "" {
			return
		}
	}
}

func (t *Terminal) drawWorkspaceMenu(m *workspaceMenu) {
	width, height, err := t.size()
	if err != nil {
		width, height = 80, 24
	}
	lines := []string{"Workspace", "Primary  " + m.primary, m.summary}
	count := min(len(m.rows), max(1, height-len(lines)-2))
	start := max(0, m.selected-count+1)
	for i := start; i < start+count; i++ {
		marker := "  "
		if i == m.selected {
			marker = "❯ "
		}
		lines = append(lines, marker+m.rows[i].label)
	}
	lines = append(lines, "↑↓ select    enter use    esc close")
	if height < len(lines) {
		lines = lines[3 : 3+count]
	}
	for i, line := range lines {
		var c composer
		c.set(line)
		c.cursor = 0
		lines[i], _ = c.viewport(max(1, width-1))
	}
	t.drawPanelAt(lines, 0, 0, width, height)
}

// Update only after an edit. A command prepared by the menu starts with its
// completion dismissed until the user changes the draft.
func (c *composer) updateWorkspaceActions() {
	c.workspaceActions = nil
	c.workspaceAction = 0
	if c.cursor != len(c.text) {
		return
	}
	command, query, separated := pickerArgument(strings.TrimLeft(string(c.text), " \t\r\n"))
	if command != "/workspace" || !separated {
		return
	}
	query = strings.ToLower(strings.TrimSpace(query))
	for _, action := range []string{"list", "add", "remove", "clear"} {
		if strings.HasPrefix(action, query) {
			c.workspaceActions = append(c.workspaceActions, action)
		}
	}
}

func (c *composer) workspaceActionKey(k key) bool {
	if len(c.workspaceActions) == 0 {
		return false
	}
	action := c.workspaceActions[c.workspaceAction]
	switch k {
	case up, down, selectUp, selectDown, pageUp, pageDown, selectPageUp, selectPageDown:
		delta := verticalDelta(k, c.pageRows)
		c.workspaceAction = wrapSelection(c.workspaceAction, delta, len(c.workspaceActions))
	case 27:
		c.workspaceActions = nil
	case '\t', '\r', '\n':
		command := "/workspace " + action
		if k != '\t' && (action == "clear" || action == "list") && string(c.text) == command {
			return false
		}
		if action == "add" || action == "remove" {
			command += " "
		}
		c.set(command)
	default:
		return false
	}
	return true
}
