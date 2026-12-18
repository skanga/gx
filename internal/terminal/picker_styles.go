package terminal

import (
	"fmt"
	"gx/internal/gateway"
	"gx/internal/syntax"
)

// fx names the background used by browsing pickers after the approval button.
const pickerFill = "approval_button_inactive"

// Apply styles after clipping, so escape sequences never consume label space.
func paintPickerRows(rows []string, selected int, selection string, palette syntax.Palette) {
	for i, line := range rows {
		slot := "dim"
		if i == selected {
			slot = selection
		}
		rows[i] = palette.Paint(slot, line)
	}
}

func (p *sessionPicker) stageMenu() bool {
	switch p.label {
	case "Effort", "Reasoning", "Speed", "Provider", "Google credential", "Team":
		return true
	}
	return false
}

// Keep the options in the editable frame, above the current search. Filtering
// and resizing must replace the old choices rather than add to scrollback.
func (p *sessionPicker) stageRows(width, height int, palette syntax.Palette) []string {
	if width < 1 || height < 1 {
		return nil
	}
	if len(p.items) == 0 {
		return []string{palette.Paint("dim", clipPanelText("No matches", width))}
	}
	count := min(len(p.items), height)
	start := max(0, min(p.selected-count/2, len(p.items)-count))
	rows := make([]string, count)
	slot := "selected_completion"
	if p.label == "Google credential" || p.label == "Team" {
		slot = pickerFill
	}
	open, _ := palette.Style(slot, "", "")
	for i, item := range p.items[start : start+count] {
		marker := "  "
		if open == "" && start+i == p.selected {
			marker = "❯ "
		}
		text := gateway.SafeLine(item.text)
		if width > 6 {
			text = fmt.Sprintf("%s%d  %s", marker, start+i+1, text)
		}
		rows[i] = clipPanelText(text, width)
	}
	paintPickerRows(rows, p.selected-start, slot, palette)
	return rows
}
