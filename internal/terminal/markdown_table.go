package terminal

import (
	"fmt"
	"strings"

	"github.com/rivo/uniseg"
	tableast "github.com/yuin/goldmark/extension/ast"
	"github.com/yuin/goldmark/text"
)

func (m *MarkdownStream) flushTable() {
	if m.table.Len() == 0 {
		return
	}
	src := []byte(m.table.String())
	m.table.Reset()
	doc := askMarkdown.Parser().Parse(text.NewReader(src))
	table, ok := doc.FirstChild().(*tableast.Table)
	if !ok || table.NextSibling() != nil {
		fmt.Fprint(m.out, string(src))
		return
	}
	var rows [][]string
	widths := make([]int, len(table.Alignments))
	for row := table.FirstChild(); row != nil; row = row.NextSibling() {
		cells := make([]string, len(widths))
		i := 0
		for cell := row.FirstChild(); cell != nil && i < len(cells); cell = cell.NextSibling() {
			cells[i] = strings.Join(strings.Fields(m.renderInline(cell, src, false)), " ")
			widths[i] = max(1, widths[i], uniseg.StringWidth(cells[i]))
			i++
		}
		rows = append(rows, cells)
	}
	columns := m.columns()
	available := columns - 3*len(widths) - 1
	minWidth := 0
	for _, w := range widths {
		minWidth += min(w, 10)
	}
	if minWidth > available {
		if len(rows) == 1 {
			for _, cell := range rows[0] {
				fmt.Fprintln(m.out, cell)
			}
		}
		for i, row := range rows[1:] {
			if i > 0 {
				fmt.Fprintln(m.out, strings.Repeat("─", columns))
			}
			for j, value := range row {
				for _, line := range wrapCell(rows[0][j]+": "+value, columns) {
					fmt.Fprintln(m.out, line)
				}
			}
		}
		return
	}
	// Cap the wider columns first. Short labels and numeric columns keep
	// their natural width while the prose shares the remaining space.
	lo, hi := 1, available
	for lo < hi {
		mid := (lo + hi + 1) / 2
		total := 0
		for _, w := range widths {
			total += min(w, mid)
		}
		if total <= available {
			lo = mid
		} else {
			hi = mid - 1
		}
	}
	for i := range widths {
		widths[i] = min(widths[i], lo)
	}
	border := func(left, sep, right string) {
		fmt.Fprint(m.out, left)
		for i, w := range widths {
			if i > 0 {
				fmt.Fprint(m.out, sep)
			}
			fmt.Fprint(m.out, strings.Repeat("─", w+2))
		}
		fmt.Fprintln(m.out, right)
	}
	border("┌", "┬", "┐")
	for i, row := range rows {
		height := 1
		cells := make([][]string, len(row))
		for j, cell := range row {
			cells[j] = wrapCell(cell, widths[j])
			height = max(height, len(cells[j]))
		}
		for line := 0; line < height; line++ {
			fmt.Fprint(m.out, "│")
			for j, cell := range cells {
				value := ""
				if line < len(cell) {
					value = cell[line]
				}
				fmt.Fprint(m.out, " ", value, strings.Repeat(" ", max(0, widths[j]-uniseg.StringWidth(value))), " │")
			}
			fmt.Fprintln(m.out)
		}
		if i == 0 && len(rows) > 1 {
			border("├", "┼", "┤")
		}
	}
	border("└", "┴", "┘")
}

func wrapCell(cell string, width int) []string {
	var rows []string
	var line strings.Builder
	used := 0
	flush := func() { rows = append(rows, line.String()); line.Reset(); used = 0 }
	for _, word := range strings.Fields(cell) {
		if used > 0 {
			if used+1+uniseg.StringWidth(word) > width {
				flush()
			} else {
				line.WriteByte(' ')
				used++
			}
		}
		g := uniseg.NewGraphemes(word)
		for g.Next() {
			if used > 0 && used+g.Width() > width {
				flush()
			}
			line.WriteString(g.Str())
			used += g.Width()
		}
	}
	if line.Len() > 0 || len(rows) == 0 {
		flush()
	}
	return rows
}
