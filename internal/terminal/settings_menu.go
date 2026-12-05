package terminal

import (
	"context"
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/charmbracelet/x/term"
	"github.com/rivo/uniseg"

	"gx/internal/profile"
	"gx/internal/provider"
)

type settingRow struct{ key, label, category, description string }

var settingsRows = []settingRow{
	{"context", "Status line context", "Interface", "Show context usage in the status line"},
	{"session", "Status line session", "Interface", "Show the session title in the status line"},
	{"workspace", "Status line workspace", "Interface", "Show the workspace path and Git branch in the status line"},
	{"history", "Prompt history", "Advanced", "Save accepted prompts and slash commands for composer history"},
}
var settingsCategories = []string{"All", "Interface", "Advanced"}

type settingsPanel struct {
	statusOnly         bool
	category, selected int
	query              composer
}

func (p *settingsPanel) rows() []settingRow {
	var rows []settingRow
	query := strings.ToLower(strings.TrimSpace(string(p.query.text)))
	for _, row := range settingsRows {
		if p.statusOnly && row.key == "history" || p.category != 0 && settingsCategories[p.category] != row.category {
			continue
		}
		if strings.Contains(strings.ToLower(row.label+" "+row.category+" "+row.description), query) {
			rows = append(rows, row)
		}
	}
	return rows
}
func (p *settingsPanel) input(ev inputEvent) (close bool, change string) {
	rows := p.rows()
	switch {
	case ev.pasted:
		if !p.statusOnly {
			p.query.insertPaste(strings.Join(strings.Fields(ev.line), " "), false)
			p.selected = 0
		}
	case ev.key == 3 || ev.key == 27:
		return true, ""
	case ev.key == up || ev.key == down:
		if n := len(rows); n > 0 {
			delta := 1
			if ev.key == up {
				delta = -1
			}
			p.selected = (p.selected + n + delta) % n
		}
	case ev.key == left || ev.key == right || ev.key == '\r' || ev.key == '\n':
		if len(rows) > 0 {
			return false, rows[p.selected].key
		}
	case ev.key == '\t' || ev.key == backTab:
		if !p.statusOnly {
			delta := 1
			if ev.key == backTab {
				delta = -1
			}
			p.category = (p.category + len(settingsCategories) + delta) % len(settingsCategories)
			p.selected = 0
		}
	default:
		if !p.statusOnly {
			p.query.edit(ev.key)
			p.selected = 0
		}
	}
	return false, ""
}
func onOff(v bool) string {
	if v {
		return "on"
	}
	return "off"
}

func (t *Terminal) drawSettings(p *settingsPanel, history bool) {
	w, h, err := term.GetSize(t.fd)
	if err != nil || w < 2 || h < 4 {
		w, h = 80, 24
	}
	header := "Status line"
	hint := "↑↓ navigate   ←→ change   esc close"
	if !p.statusOnly {
		tabs := append([]string(nil), settingsCategories...)
		tabs[p.category] = "[" + tabs[p.category] + "]"
		header = "Settings   " + strings.Join(tabs, "  ")
		hint = "↑↓ navigate   tab category   ←→ change   esc close"
	}
	lines := []string{header}
	rows := p.rows()
	count := min(len(rows), max(1, h-4))
	start := 0
	if count > 0 {
		start = max(0, p.selected-count+1)
	}
	for i, row := range rows[start : start+count] {
		label := row.label
		if p.statusOnly {
			label = strings.TrimPrefix(label, "Status line ")
			label = strings.ToUpper(label[:1]) + label[1:]
		}
		marker := "  "
		if i+start == p.selected {
			marker = "> "
		}
		value := t.statusItems[row.key]
		if row.key == "history" {
			value = history
		}
		options := onOff(value)
		if p.statusOnly {
			if value {
				options = "off  [on]"
			} else {
				options = "[off]  on"
			}
		}
		lines = append(lines, fmt.Sprintf("%s%-23s %s", marker, label, options))
	}
	if len(rows) == 0 {
		lines = append(lines, "No settings found.")
	}
	lines = append(lines, hint)
	clipPanelLines(lines, w-1)
	cursor := 0
	if !p.statusOnly {
		q, back := p.query.viewport(max(0, w-3))
		lines = append(lines, "> "+q)
		cursor = min(w-1, 2+uniseg.StringWidth(q)-back)
	}
	t.drawPanelAt(lines, len(lines)-1, cursor, w, h)
}

func (t *Terminal) refreshWorkspaceLabel() {
	t.workspaceLabel = ""
	if !t.statusItems["workspace"] {
		return
	}
	t.workspaceLabel = t.Repo
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", "-C", t.Repo, "symbolic-ref", "--short", "--quiet", "HEAD")
	if data, err := cmd.Output(); err == nil {
		t.workspaceLabel += " (" + strings.TrimSpace(string(data)) + ")"
	}
	t.workspaceLabel = statusLine(t.workspaceLabel, 2048)
}

func (t *Terminal) refreshContextLabel() {
	t.contextLabel = ""
	if !t.statusItems["context"] {
		return
	}
	t.contextLabel = "context: —"
	if n, ok := t.Agent.Session.LastInputTokens(); ok {
		t.contextLabel = fmt.Sprintf("context: %d tokens", n)
		if c, ok := t.Agent.Provider.(*provider.Client); ok {
			if w := c.ContextWindow(); w > 0 {
				t.contextLabel = fmt.Sprintf("context: %d/%d tokens", n, w)
			}
		}
	}
}
func (t *Terminal) statusSegments(width int) string {
	var parts []string
	if t.contextLabel != "" {
		parts = append(parts, t.contextLabel)
	}
	if t.statusItems["session"] {
		if title := t.Agent.Session.CurrentTitle(); title != "" {
			parts = append(parts, statusLine(title, 256))
		}
	}
	if t.workspaceLabel != "" {
		label := t.workspaceLabel
		if uniseg.StringWidth(strings.Join(append(parts, label), " · ")) >= width {
			full := statusLine(t.Repo, 2048)
			if tail, ok := strings.CutPrefix(label, full); ok {
				label = statusLine(filepath.Base(t.Repo), 256) + tail
			}
		}
		parts = append(parts, label)
	}
	return strings.Join(parts, " · ")
}

func (t *Terminal) toggleStatusItem(key string) error {
	v := !t.statusItems[key]
	if _, err := profile.SetStatusLine(t.Storage, key, &v); err != nil {
		return err
	}
	t.statusItems[key] = v
	if key == "context" {
		t.refreshContextLabel()
	}
	if key == "workspace" {
		t.refreshWorkspaceLabel()
	}
	return nil
}
