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

func (p *sessionPicker) modelColumns(width int, grouped bool) modelColumns {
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
	if grouped {
		cols.widths[0] = 0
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
	total := max(1, len(p.all))
	if height >= 7 && p.modelPassCount > 0 && p.modelPassCount < len(p.all) {
		total += 3 // Two headings and a blank line between the groups.
	}
	retryingFirstLoad := !p.loading && len(p.all) == 0 && !p.retryCatalogAt.IsZero()
	listHeight := min(height, 2+min(20, total))
	rowCount := listHeight
	if !retryingFirstLoad && p.catalogNotice != "" && listHeight+2 <= height {
		rowCount += 2
	}
	rows := make([]string, rowCount)
	top := min(2, listHeight-1)
	placeNotice := func(after int) {
		if p.catalogNotice != "" && after+1 < len(rows) {
			rows[after+1] = palette.Paint("dim", skillCell("  "+p.catalogNotice, width))
		}
	}
	if top > 0 {
		tab := "All"
		if len(p.modelTabs) > 0 {
			tab = p.modelTabs[p.modelTab]
		}
		rows[0] = palette.Paint("dim", skillCell("models   < "+tab+" >", width))
	}
	if len(p.items) == 0 {
		message := "no matching models."
		switch {
		case retryingFirstLoad:
			message = p.catalogNotice
		case p.loading:
			message = "Loading models…"
		case p.query == "":
			message = "no models."
		}
		rows[top] = palette.Paint("dim", skillCell(message, width))
		placeNotice(top + 1)
		return rows
	}
	body := listHeight - top
	lead := 0
	if body >= 5 && p.modelPassCount > 0 && p.query == "" {
		for lead < len(p.items) && p.items[lead].facts[0] != "" {
			lead++
		}
		if lead == len(p.items) {
			lead = 0
		}
	}
	grouped := lead > 0
	count := min(body, len(p.items))
	if grouped {
		count = min(body-3, len(p.items))
	}
	p.modelFirst = max(0, min(p.modelFirst, p.selected, len(p.items)-count))
	p.modelFirst = max(p.modelFirst, p.selected-count+1)
	indent := ""
	if width > 2 {
		indent = "  "
	}
	cols := p.modelColumns(width-len(indent), grouped)
	firstLine, lines := p.modelFirst, len(p.items)
	if grouped {
		lines += 3
		switch {
		case p.modelFirst > lead:
			firstLine += 3
		case p.modelFirst == lead:
			firstLine += 2
		case p.modelFirst > 0:
			firstLine++
		}
		firstLine = min(firstLine, max(0, lines-body))
	}
	shown := min(body, lines-firstLine)
	placeNotice(top + shown)
	for i := 0; i < shown; i++ {
		index := firstLine + i
		if grouped {
			switch {
			case index == 0 || index == lead+2:
				title := "Token Pass"
				if index > 0 {
					title = "All Models"
				}
				rows[top+i] = indent + palette.Paint("selected_completion", skillCell(title, width-len(indent)))
				continue
			case index == lead+1:
				continue
			case index <= lead:
				index--
			default:
				index -= 3
			}
		}
		item := p.items[index]
		marker, style := indent, "dim"
		if index == p.selected {
			style = "selected_completion"
			if code, _ := palette.Style(style, "", ""); code == "" && indent != "" {
				marker = "❯ "
			}
		}
		rows[top+i] = palette.Paint(style, marker+cols.row(item))
	}
	return rows
}
