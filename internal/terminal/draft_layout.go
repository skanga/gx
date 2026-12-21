package terminal

import (
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/rivo/uniseg"

	"gx/internal/syntax"
)

// Offsets refer to runes in the editable buffer. A soft boundary belongs to
// the next row, even when the cursor moves vertically to the right margin.
type draftRow struct{ start, end, last, width, prefix int }
type draftUnit struct {
	runes, bytes, cells int
	separator, atomic   bool
}

func (c *composer) visualRows(cols, firstWidth int) []draftRow {
	return c.wrapDraft(cols, firstWidth, max(1, cols-2), true)
}

func (c *composer) wrapDraft(cols, firstWidth, nextWidth int, wrapWords bool) []draftRow {
	raw := string(c.text)
	atoms := make(map[int]draftUnit, len(c.pastes)+len(c.bound))
	atom := func(start, end int, visible string) {
		atoms[start] = draftUnit{runes: end - start, bytes: len(string(c.text[start:end])), cells: uniseg.StringWidth(visible), atomic: true}
	}
	for _, b := range c.pastes {
		atom(b.start, b.end, string(c.text[b.start:b.end]))
	}
	for _, b := range c.bound {
		atom(b.start, b.end(), b.skill.Name)
	}
	unitAt := func(i, offset int) draftUnit {
		if u, ok := atoms[i]; ok {
			return u
		}
		r := raw[offset]
		if r < utf8.RuneSelf && (offset+1 == len(raw) || raw[offset+1] < utf8.RuneSelf) {
			return draftUnit{runes: 1, bytes: 1, cells: 1, separator: r == ' ' || r == '\t' || r == '\n'}
		}
		cluster, _, w, _ := uniseg.FirstGraphemeClusterInString(raw[offset:], -1)
		return draftUnit{runes: utf8.RuneCountInString(cluster), bytes: len(cluster), cells: w, separator: r == ' ' || r == '\t' || r == '\n'}
	}
	var rows []draftRow
	start, last, column, width := 0, 0, 0, max(1, firstWidth)
	wordStart := true
	for i, offset := 0, 0; i < len(c.text); {
		if c.text[i] == '\n' {
			rows = append(rows, draftRow{start, i, i, width, cols - width})
			i++
			offset++
			start, last, column, width = i, i, 0, nextWidth
			wordStart = true
			continue
		}
		u := unitAt(i, offset)
		if c.text[i] == '\t' {
			u.cells = draftTabWidth(cols-width, column, width)
		}
		wrap := column > 0 && u.cells > 0 && (!wrapWords || c.text[i] != ' ') && column+u.cells > width
		if wrapWords && !wrap && column > 0 && wordStart && !u.separator && !u.atomic {
			w := u.cells
			for j, k := i+u.runes, offset+u.bytes; j < len(c.text) && w <= nextWidth; {
				next := unitAt(j, k)
				if next.separator || next.atomic {
					break
				}
				w += next.cells
				j += next.runes
				k += next.bytes
			}
			wrap = w <= nextWidth && column+w > width
		}
		if wrap {
			rows = append(rows, draftRow{start, i, last, width, cols - width})
			start, column, width = i, 0, nextWidth
		}
		last = i
		column += u.cells
		wordStart = u.separator || u.atomic
		i += u.runes
		offset += u.bytes
	}
	return append(rows, draftRow{start, len(c.text), len(c.text), width, cols - width})
}

// fx reserves four footer rows and allows the draft half the remaining
// height plus its current row. Short terminals show a single draft row.
func draftPageRows(height int) int {
	if content := height - 4; content > 4 {
		return 1 + content/2
	}
	return 1
}

func verticalDelta(k key, rows int) int {
	switch k {
	case up, selectUp:
		return -1
	case down, selectDown:
		return 1
	case pageUp, selectPageUp:
		return -max(1, rows)
	case pageDown, selectPageDown:
		return max(1, rows)
	}
	return 0
}

// Crossing either edge of a cyclic menu lands on the opposite end.
func wrapSelection(index, delta, count int) int {
	if count == 0 {
		return 0
	}
	next := index + delta
	if next < 0 {
		return count - 1
	}
	if next >= count {
		return 0
	}
	return next
}

// Layout is shared by the painter and arrow keys until an edit or resize.
func (c *composer) layoutDraft(cols, firstWidth int) {
	if c.rows != nil && cols == c.layoutCols && firstWidth == c.layoutFirstWidth {
		return
	}
	if cols != c.layoutCols || firstWidth != c.layoutFirstWidth {
		c.movingVertically = false
	}
	c.layoutCols, c.layoutFirstWidth = cols, firstWidth
	c.rows = c.visualRows(cols, firstWidth)
	if len(c.rows) > 1 && firstWidth < cols-2 {
		c.rows = c.visualRows(cols, cols-2)
	}
}

func draftRowAt(rows []draftRow, cursor int) int {
	return sort.Search(len(rows), func(i int) bool { return rows[i].start > cursor }) - 1
}

// Tab stops use absolute terminal columns and stop before the right margin.
func draftTabWidth(prefix, column, width int) int {
	if width == 0 {
		return 4
	}
	return min(8-(prefix+column)%8, max(0, width-1-column))
}

func (c *composer) rowSegment(row draftRow, end int, palette syntax.Palette) string {
	return c.rowRange(row, row.start, end, 0, palette)
}

func (c *composer) rowRange(row draftRow, start, end, column int, palette syntax.Palette) string {
	originalStart := start
	var b strings.Builder
	for i := start; i < end; i++ {
		if c.text[i] != '\t' {
			continue
		}
		part := c.renderDraftRange(start, i, palette)
		b.WriteString(part)
		column += blockWidth(part)
		n := draftTabWidth(row.prefix, column, row.width)
		b.WriteString(strings.Repeat(" ", n))
		column += n
		start = i + 1
	}
	tail := c.renderDraftRange(start, end, palette)
	if start == originalStart {
		return tail
	}
	b.WriteString(tail)
	return b.String()
}

func (c *composer) displayRow(row draftRow, palette syntax.Palette) string {
	lo, hi := c.selectedRange()
	lo, hi = max(row.start, lo), min(row.end, hi)
	var text string
	if lo < hi {
		before := c.rowSegment(row, lo, palette)
		column := blockWidth(before)
		selected := c.rowRange(row, lo, hi, column, palette)
		after := c.rowRange(row, hi, row.end, column+blockWidth(selected), palette)
		text = before + "\x1b[7m" + strings.ReplaceAll(selected, "\x1b[0m", "\x1b[0m\x1b[7m") + "\x1b[27m" + after
	} else {
		text = c.rowSegment(row, row.end, palette)
	}
	return clipStyledRow(text, row.width)
}

func clipStyledRow(text string, width int) string {
	if blockWidth(text) <= width {
		return text
	}
	var b strings.Builder
	cells := 0
	linked := false
	for text != "" {
		cell, w := terminalCell(text)
		if cells+w > width {
			break
		}
		if strings.HasPrefix(cell, "\x1b]8;") {
			linked = cell != closeBlockLink
		}
		cells += w
		b.WriteString(cell)
		text = text[len(cell):]
	}
	if linked {
		b.WriteString(closeBlockLink)
	}
	if strings.Contains(b.String(), "\x1b[") {
		b.WriteString("\x1b[0m")
	}
	return b.String()
}

func (c *composer) moveVisualRow(delta int) bool {
	if len(c.rows) == 0 {
		return false
	}
	i := draftRowAt(c.rows, c.cursor)
	target := max(0, min(i+delta, len(c.rows)-1))
	if target == i {
		return false
	}
	c.moveToLine(c.rows[i], c.rows[target])
	return true
}
