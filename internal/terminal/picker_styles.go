package terminal

import (
	"fmt"
	"strings"

	"github.com/rivo/uniseg"
	"gx/internal/gateway"
	"gx/internal/syntax"
)

// fx names the background used by file matches after the approval button.
const pickerFill = "approval_button_inactive"

// Apply styles after clipping, so escape sequences never consume label space.
func paintPickerRows(rows []string, selected int, palette syntax.Palette) {
	for i, line := range rows {
		slot := "dim"
		if i == selected {
			slot = "selected_completion"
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
	if p.label == "Effort" {
		// The caller has already reserved one of the ten rows for the
		// prompt, footer and minimum transcript area.
		return p.effortRows(width, max(1, height-9), palette)
	}
	if len(p.items) == 0 {
		return []string{palette.Paint("dim", clipPanelText("No matches", width))}
	}
	count := min(len(p.items), height)
	start := max(0, min(p.selected-count/2, len(p.items)-count))
	rows := make([]string, count)
	open, _ := palette.Style("selected_completion", "", "")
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
	paintPickerRows(rows, p.selected-start, palette)
	return rows
}

func (p *sessionPicker) effortRows(width, budget int, palette syntax.Palette) []string {
	var rows []string
	if budget >= 2 {
		title := fmt.Sprintf("Effort %d", len(p.items))
		header := palette.Paint("selected_completion", clipPanelText(title, width))
		if room := width - len(title) - 2; room > 0 && p.modelCurrent != "" {
			header += "  " + palette.Paint("dim", modelLabel(gateway.SafeLine(p.modelCurrent), room))
		}
		rows = append(rows, header)
		if budget >= 3 {
			rows = append(rows, "")
		}
	}
	if len(p.items) == 0 {
		return append(rows, palette.Paint("dim", clipPanelText("No levels found.", width)))
	}
	count := min(len(p.items), budget-len(rows))
	// Scroll only when the selected level would leave the visible window.
	p.effortFirst = max(0, min(p.effortFirst, len(p.items)-count, p.selected))
	p.effortFirst = max(p.effortFirst, p.selected-count+1)
	widest := 0
	for _, item := range p.items {
		widest = max(widest, uniseg.StringWidth(gateway.SafeLine(item.search)))
	}
	open, _ := palette.Style("selected_completion", "", "")
	for i := p.effortFirst; i < p.effortFirst+count; i++ {
		item := p.items[i]
		indent, slot := "  ", "dim"
		if i == p.selected {
			slot = "selected_completion"
			if open == "" {
				indent = "❯ "
			}
		}
		if width <= 2 {
			indent = ""
		}
		label := gateway.SafeLine(item.search)
		line := indent + palette.Paint(slot, clipPanelText(label, width-uniseg.StringWidth(indent)))
		if item.id != "" && item.id == p.all[p.currentEffortIndex].id && uniseg.StringWidth(indent)+widest+2+len("current") <= width {
			line += strings.Repeat(" ", widest-uniseg.StringWidth(label)+2) + palette.Paint("dim", "current")
		}
		rows = append(rows, line)
	}
	return rows
}
