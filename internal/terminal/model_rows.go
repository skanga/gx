package terminal

import (
	"strings"

	"github.com/rivo/uniseg"
	"gx/internal/syntax"
)

// Measure every model in the tab so filtering and scrolling keep facts aligned.
type modelColumns struct {
	label  int
	widths [4]int
}

func (p *sessionPicker) modelColumns(width int) modelColumns {
	tab := ""
	if p.modelTab > 0 {
		tab = p.modelTabs[p.modelTab]
	}
	cols, ok := p.modelWidths[tab]
	if !ok {
		cols.label = 8
		for _, item := range p.all {
			if tab != "" && modelProviderTab(item.id) != tab {
				continue
			}
			cols.label = max(cols.label, uniseg.StringWidth(item.text))
			for i, cell := range item.facts {
				cols.widths[i] = max(cols.widths[i], len(cell))
			}
		}
		if p.modelWidths == nil {
			p.modelWidths = make(map[string]modelColumns)
		}
		p.modelWidths[tab] = cols
	}
	minLabel := min(20, cols.label)
	room := width
	for i, w := range cols.widths {
		if w == 0 {
			continue
		}
		if room-3-w < minLabel {
			clear(cols.widths[i:])
			break
		}
		room -= 3 + w
	}
	cols.label = min(cols.label, room)
	return cols
}

func modelLabel(label string, width int) string {
	if width <= 0 {
		return ""
	}
	w := uniseg.StringWidth(label)
	if w <= width {
		return label
	}
	left := clipPanelText(label, width/2)
	rightWidth := (width - 1) / 2
	g := uniseg.NewGraphemes(label)
	start := 0
	for w > rightWidth && g.Next() {
		w -= g.Width()
		_, start = g.Positions()
	}
	return left + "…" + label[start:]
}

func (cols modelColumns) row(item pickerItem) string {
	label := modelLabel(item.text, cols.label)
	var b strings.Builder
	b.WriteString(label)
	end := uniseg.StringWidth(label)
	column := cols.label
	for i, w := range cols.widths {
		if w == 0 {
			continue
		}
		column += 3
		if cell := item.facts[i]; cell != "" {
			start := column
			if i == 1 || i == 2 {
				start += w - len(cell)
			}
			b.WriteString(strings.Repeat(" ", start-end))
			b.WriteString(cell)
			end = start + len(cell)
		}
		column += w
	}
	return b.String()
}

func (p *sessionPicker) modelRows(width, height int, palette syntax.Palette) []string {
	if width <= 0 || height <= 0 {
		return nil
	}
	rows := make([]string, min(height, 2+max(1, len(p.all))))
	top := min(2, len(rows)-1)
	if top > 0 {
		tab := "All"
		if len(p.modelTabs) > 0 {
			tab = p.modelTabs[p.modelTab]
		}
		rows[0] = palette.Paint("dim", skillCell("models   < "+tab+" >", width))
	}
	if len(p.items) == 0 {
		message := "no matching models."
		if p.loading {
			message = "Loading models…"
		}
		rows[top] = palette.Paint("dim", skillCell(message, width))
		return rows
	}
	count := min(len(rows)-top, len(p.items))
	p.modelFirst = max(0, min(p.modelFirst, p.selected, len(p.items)-count))
	p.modelFirst = max(p.modelFirst, p.selected-count+1)
	indent := ""
	if width > 2 {
		indent = "  "
	}
	cols := p.modelColumns(width - len(indent))
	for i, item := range p.items[p.modelFirst : p.modelFirst+count] {
		marker, style := indent, "dim"
		if p.modelFirst+i == p.selected {
			style = "selected_completion"
			if code, _ := palette.Style(style, "", ""); code == "" && indent != "" {
				marker = "❯ "
			}
		}
		rows[top+i] = palette.Paint(style, marker+cols.row(item))
	}
	return rows
}
