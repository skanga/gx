package terminal

import (
	"context"
	"fmt"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/rivo/uniseg"

	"gx/internal/model"
	"gx/internal/profile"
	"gx/internal/provider"
)

type settingRow struct{ key, label, category, description string }

var settingsRows = []settingRow{
	{"context", "Status line context", "Interface", "Show context usage in the status line"},
	{"session", "Status line session", "Interface", "Show the session title in the status line"},
	{"workspace", "Status line workspace", "Interface", "Show the workspace path and Git branch in the status line"},
	{profile.SlashMenuCategories, "Slash menu categories", "Interface", "Show categories and skill sources in slash-command results"},
	{profile.CollapseToolCalls, "Collapse tool calls", "Interface", "Show only a summary for each group of tool calls"},
	{profile.MessageBackground, "Message background", "Interface", "Fill the background behind your sent messages"},
	{"model", "Model", "Agent", "Choose the model used for new turns"},
	{"effort", "Reasoning effort", "Agent", "Control how much reasoning the model applies"},
	{"fast", "Fast mode", "Agent", "Use faster inference when the model supports it"},
	{"ultrafast", "Ultrafast mode", "Agent", "Request the highest-speed mode when the model supports it"},
	{"permission_mode", "Permission mode", "Agent", "Choose when gx asks before taking actions"},
	{profile.SessionTitles, "Session titles", "Agent", "Generate a short session title from the first prompt"},
	{"sound_level", "Sound level", "Notifications", "Choose off, on, or max sounds and terminal bells"},
	{"history", "Prompt history", "Advanced", "Save accepted prompts and slash commands for composer history"},
	{profile.RexSessionRename, "Rex session names", "Advanced", "In a Rex tab, name the Rex session after the chat title when Rex lets agents rename sessions"},
}
var soundLevels = []string{"off", "on", "max"}
var settingsCategories = []string{"All", "Interface", "Agent", "Notifications", "Advanced"}

type settingsPanel struct {
	values             map[string]string
	catalog            []provider.CatalogModel
	picker             *sessionPicker
	attempted          bool
	pending            []settingChange
	statusOnly         bool
	category, selected int
	query              composer
}

func (r settingRow) searchID() string {
	switch r.key {
	case "context", "session", "workspace":
		return "statusline_" + r.key
	case "fast", "ultrafast":
		return r.key + "_mode"
	case "history":
		return "prompt_history"
	}
	return r.key
}

func (p *settingsPanel) rows() []settingRow {
	var results menuFilter[settingRow]
	query := string(p.query.text)
	for _, row := range settingsRows {
		if p.statusOnly && !strings.HasPrefix(row.label, "Status line ") || p.category != 0 && settingsCategories[p.category] != row.category {
			continue
		}
		results.add(row, query, 2, row.label, row.searchID(), row.description, p.values[row.key])
	}
	return results.rows
}

func (p *settingsPanel) input(ev inputEvent) (close bool, change string) {
	rows := p.rows()
	switch {
	case ev.pasted:
		if !p.statusOnly {
			p.query.insertPaste(strings.Join(strings.Fields(ev.line), " "), false)
			p.selected = 0
		}
	case ev.key == 3 || ev.queryKey(len(p.query.text) == 0) == 27:
		return true, ""
	case verticalDelta(ev.key, ev.pageRows) != 0:
		p.selected = wrapSelection(p.selected, verticalDelta(ev.key, ev.pageRows), len(rows))
	case ev.key == left || ev.key == right || ev.key == '\r' || ev.key == '\n':
		if len(rows) > 0 {
			key := rows[p.selected].key
			if key == "model" && ev.key == left || !p.statusOnly && key != "model" && (ev.key == '\r' || ev.key == '\n') {
				return false, ""
			}
			return false, key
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

type settingChange struct {
	key   string
	delta int
}

func (t *Terminal) settingValue(p *settingsPanel, key string, history bool) string {
	switch key {
	case "sound_level":
		return t.sound.Level()
	case "model":
		return t.Model
	case "fast":
		return onOff(!t.ultrafastMode() && t.Agent.Session.FastMode(t.FastOverride, t.fastDefault))
	case "effort":
		effort := model.EffectiveEffort(t.effortLevels(p.catalog), t.Agent.Session.ReasoningEffort())
		if effort == "auto" {
			return "default"
		}
		return effort
	case "ultrafast":
		return onOff(t.ultrafastMode())
	case "permission_mode":
		return strings.ReplaceAll(t.Agent.PermissionMode(), "-", " ")
	case profile.MessageBackground:
		return onOff(t.messageBackground)
	case profile.SlashMenuCategories:
		return onOff(t.slashMenuCategories)
	case profile.CollapseToolCalls:
		return onOff(t.collapseTools)
	case profile.SessionTitles:
		return onOff(t.sessionTitles)
	case profile.RexSessionRename:
		return onOff(t.rexSessionRename)
	case "history":
		return onOff(history)
	}
	return onOff(t.statusItems[key])
}

func needsModelCatalog(key string) bool {
	return key == "model" || key == "fast" || key == "ultrafast" || key == "effort"
}

func (p *settingsPanel) supportsFast(id string) bool {
	for _, m := range p.catalog {
		if m.ID == id {
			return m.Capabilities != nil && m.Fast
		}
	}
	return false
}

func (t *Terminal) changeAgentSetting(p *settingsPanel, change settingChange) error {
	switch change.key {
	case "sound_level":
		i := max(0, slices.Index(soundLevels, t.sound.Level()))
		return t.setSound(soundLevels[(i+change.delta+len(soundLevels))%len(soundLevels)])
	case "permission_mode":
		return t.changePermissionMode(nextPermissionMode(t.Agent.PermissionMode(), change.delta), permissionChange{save: true})
	case "model":
		p.picker = t.modelPicker(p.catalog)
	case "effort":
		levels := t.effortLevels(p.catalog)
		current := model.EffectiveEffort(levels, t.Agent.Session.ReasoningEffort())
		next := levels[(slices.Index(levels, current)+len(levels)+change.delta)%len(levels)]
		return t.changeEffort(next, false)
	case "ultrafast":
		enabled := !t.ultrafastMode()
		if enabled && !slices.ContainsFunc(p.catalog, func(m provider.CatalogModel) bool { return m.ID == t.Model && m.Capabilities != nil && m.Ultrafast }) {
			return nil
		}
		return t.setUltrafast(enabled, true)
	case "fast":
		enabled := t.ultrafastMode() || !t.Agent.Session.FastMode(t.FastOverride, t.fastDefault)
		if enabled && !p.supportsFast(t.Model) {
			return nil
		}
		return t.setFast(enabled, true, false)
	}
	return nil
}

func (t *Terminal) settingsModelInput(p *settingsPanel, client *provider.Client, ev inputEvent) {
	if ev.key == 3 || ev.key == 27 || ev.key == left {
		p.picker = nil
		return
	}
	chosen, err := p.picker.input(ev)
	if err != nil {
		t.print(err.Error() + "\n")
		return
	}
	if chosen {
		id := p.picker.items[p.picker.selected].id
		fast := p.supportsFast(id) && t.Agent.Session.FastMode(t.FastOverride, t.fastDefault)
		ultra := t.ultrafastMode() && slices.ContainsFunc(p.catalog, func(m provider.CatalogModel) bool { return m.ID == id && m.Capabilities != nil && m.Ultrafast })
		if ultra {
			fast = false
		}
		t.applyModelSpeed(client, id, t.Agent.Session.ReasoningEffort(), &fast, ultra)
		p.picker = nil
	}
}

func (t *Terminal) drawSettings(p *settingsPanel, history bool) {
	if p.picker != nil {
		t.drawPicker(p.picker, p.picker.prefix())
		return
	}
	w, h, err := t.size()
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
	// Use the same snapshot for filtering, drawing, and the next keystroke.
	if p.values == nil {
		p.values = make(map[string]string, len(settingsRows))
	}
	for _, row := range settingsRows {
		if !p.statusOnly || strings.HasPrefix(row.label, "Status line ") {
			p.values[row.key] = t.settingValue(p, row.key, history)
		}
	}
	rows := p.rows()
	p.selected = max(0, min(p.selected, len(rows)-1))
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
		options := p.values[row.key]
		if p.statusOnly {
			if t.statusItems[row.key] {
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
	if pending := t.settingCheck.status(); pending != "" {
		hint = pending
		if t.escapeHint != "" {
			hint = t.escapeHint
		}
	}
	lines = append(lines, hint)
	clipPanelLines(lines, w-1)
	paintPickerRows(lines[1:1+count], p.selected-start, t.currentPalette(t.colorEnabled()))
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
	t.workspaceLabel = t.launchDirectory()
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", "-C", t.launchDirectory(), "symbolic-ref", "--short", "--quiet", "HEAD")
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
			if w := c.ContextWindowFor(t.Model); w > 0 {
				t.contextLabel = fmt.Sprintf("context: %d/%d tokens", n, w)
			}
		}
	}
}
func (t *Terminal) statusSegments(width int) string {
	var parts []string
	if attention := t.mcpStatuses.Attention(); attention != "" {
		parts = append(parts, attention)
	}
	if t.monitorCount == 1 {
		parts = append(parts, "1 monitor")
	} else if t.monitorCount > 1 {
		parts = append(parts, fmt.Sprintf("%d monitors", t.monitorCount))
	}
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
			full := statusLine(t.launchDirectory(), 2048)
			if tail, ok := strings.CutPrefix(label, full); ok {
				label = statusLine(filepath.Base(t.launchDirectory()), 256) + tail
			}
		}
		parts = append(parts, label)
	}
	return strings.Join(parts, " · ")
}

func (t *Terminal) toggleStatusItem(key string, announce bool) error {
	current := t.statusItems[key]
	enabled := !current
	return t.changeSetting("settings", "statusline_"+key, onOff(current), onOff(enabled), "setting", func() error {
		if _, err := profile.SetStatusLine(t.Storage, key, &enabled); err != nil {
			return err
		}
		t.statusItems[key] = enabled
		switch key {
		case "context":
			t.refreshContextLabel()
		case "workspace":
			t.refreshWorkspaceLabel()
		}
		if announce {
			t.print("statusline: " + key + ": " + onOff(enabled) + "\n")
		}
		return nil
	})
}
