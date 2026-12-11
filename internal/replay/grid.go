// Package replay renders terminal tapes without writing their control sequences to the host.
package replay

import (
	"errors"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/rivo/uniseg"
)

// Coordinates inside the emulator are zero-based. A continuation occupies the
// second cell of a wide grapheme and contributes no bytes to a grid snapshot.
const continuation = "\x00"

// fx budgets 8 MiB for rendered cells at 32 bytes per cell.
const maxGridCells = (8 << 20) / 32

type cursor struct {
	row, col     int
	wrap, origin bool
}

type screen struct {
	cursor
	lines            [][]string
	top, bottom      int
	saved            *cursor
	autowrap, insert bool
}

type grid struct {
	screen
	cols, rows                int
	normal                    *screen
	visible                   bool
	tabs                      []bool
	state                     byte
	params                    [16]int
	private                   byte
	hasDigit                  bool
	encoding                  []byte
	syncBytes                 []byte
	syncing                   bool
	stringEsc                 bool
	stringBytes               int
	intermediates, separators int
	previousEnd               [2]string
	lastRow, lastCol          int
}

func (g *grid) resize(cols, rows int) error {
	if cols < 1 || rows < 1 || int64(cols)*int64(rows) > maxGridCells {
		return errors.New("invalid grid size")
	}
	if cols == g.cols && rows == g.rows {
		return nil
	}
	if g.rows == 0 {
		g.autowrap, g.visible = true, true
	}
	resizeScreen := func(s *screen) {
		lines := make([][]string, rows)
		for y := range lines {
			lines[y] = make([]string, cols)
			if y < len(s.lines) {
				copy(lines[y], s.lines[y])
				if cols < len(s.lines[y]) && s.lines[y][cols] == continuation {
					lines[y][cols-1] = ""
				}
			}
		}
		s.lines = lines
		s.col, s.row = min(cols-1, s.col), min(rows-1, s.row)
		s.origin, s.top, s.bottom = false, 0, rows-1
	}
	resizeScreen(&g.screen)
	if g.normal != nil {
		resizeScreen(g.normal)
	}
	tabs := make([]bool, cols)
	for i := 8; i < cols; i += 8 {
		tabs[i] = true
	}
	copy(tabs, g.tabs)
	g.tabs = tabs
	g.cols, g.rows, g.lastCol = cols, rows, -1
	return nil
}

func (g *grid) snapshot() string {
	var out strings.Builder
	for _, line := range g.lines {
		out.WriteByte('|')
		for _, ch := range line {
			switch ch {
			case "":
				out.WriteByte(' ')
			case continuation:
			default:
				out.WriteString(ch)
			}
		}
		out.WriteString("|\n")
	}
	return out.String()
}

func (g *grid) scroll(top, bottom, n int, down bool) {
	if bottom < top {
		return
	}
	rows := g.lines[top : bottom+1]
	n = min(n, len(rows))
	if down {
		slices.Reverse(rows)
	}
	// Rotate row slices to reuse their storage when a region scrolls.
	recycled := slices.Clone(rows[:n])
	copy(rows, rows[n:])
	copy(rows[len(rows)-n:], recycled)
	for _, row := range recycled {
		clear(row)
	}
	if down {
		slices.Reverse(rows)
	}
}

func (g *grid) advance() {
	if g.row == g.bottom {
		g.scroll(g.top, g.bottom, 1, false)
	} else {
		g.row = min(g.rows-1, g.row+1)
	}
}

func erase(line []string, first, last int) {
	if last <= first {
		return
	}
	if first > 0 && line[first] == continuation {
		first--
	}
	if last < len(line) && line[last] == continuation {
		last++
	}
	clear(line[first:last])
}

func (g *grid) shiftCells(n int, insert bool) {
	line := g.lines[g.row]
	start := g.col
	n = min(n, len(line)-start)
	if line[start] == continuation {
		erase(line, start, start+1)
	}
	if insert {
		if end := len(line) - n; end > start && line[end] == continuation {
			erase(line, end, end+1)
		}
		copy(line[start+n:], line[start:])
		clear(line[start : start+n])
	} else {
		erase(line, start, start+n)
		copy(line[start:], line[start+n:])
		clear(line[len(line)-n:])
	}
}

func (g *grid) put(text string, width int) {
	if width == 0 || width > g.cols {
		return
	}
	if g.wrap && g.autowrap {
		g.col = 0
		g.advance()
	}
	g.wrap = false
	if g.col+width > g.cols {
		if g.autowrap {
			g.col = 0
			g.advance()
		} else {
			g.col = g.cols - width
		}
	}
	if g.insert {
		g.shiftCells(width, true)
	}
	line := g.lines[g.row]
	if width == 1 && g.col == g.cols-1 {
		g.previousEnd[1] = line[g.col]
		if g.col > 0 {
			g.previousEnd[0] = line[g.col-1]
		}
	}
	erase(line, g.col, g.col+width)
	line[g.col] = text
	if width == 2 {
		line[g.col+1] = continuation
	}
	g.lastRow, g.lastCol = g.row, g.col
	g.col += width
	if g.col >= g.cols {
		g.col = g.cols - 1
		g.wrap = g.autowrap
	}
}

func (g *grid) printable(text string) error {
	width := 1
	if text[0] >= utf8.RuneSelf || text == "\x7f" {
		width = min(2, uniseg.StringWidth(text))
	}
	if g.lastCol >= 0 && (width == 0 || text[0] >= utf8.RuneSelf || len(g.lines[g.lastRow][g.lastCol]) > 1) {
		old := g.lines[g.lastRow][g.lastCol]
		joined := old + text
		if old != "" && (width == 0 || uniseg.GraphemeClusterCount(joined) == 1) {
			_, baseLen := utf8.DecodeRuneInString(old)
			if len(joined)-baseLen > 64 {
				return errors.New("combining pool capacity exceeded")
			}
			w := min(2, uniseg.StringWidth(joined))
			if strings.ContainsRune("#*0123456789", rune(old[0])) && text == "\u20e3" {
				w = 2
			}
			line := g.lines[g.lastRow]
			wide := g.lastCol+1 < g.cols && line[g.lastCol+1] == continuation
			if w <= 1 || wide {
				line[g.lastCol] = joined
				return nil
			}
			// A selector can widen a glyph after its original frame was rendered.
			// Restore the cells it displaced if the wider glyph wraps early.
			if g.lastCol == g.cols-1 {
				line[g.lastCol] = g.previousEnd[1]
				if g.lastCol > 0 {
					line[g.lastCol-1] = g.previousEnd[0]
				}
			} else {
				erase(line, g.lastCol, g.lastCol+1)
			}
			g.row, g.col, g.wrap = g.lastRow, g.lastCol, false
			g.put(joined, w)
			return nil
		}
	}
	g.put(text, width)
	return nil
}

func (g *grid) feed(data []byte, deferSync bool) error {
	const endSync = "\x1b[?2026l"
	if len(g.encoding) > 0 {
		data = append(g.encoding, data...)
		g.encoding = nil
	}
	for len(data) > 0 {
		remaining := data
		b := data[0]
		data = data[1:]
		if g.syncing && deferSync {
			if len(g.syncBytes) >= 1<<20 {
				return errors.New("synchronized update too large")
			}
			g.syncBytes = append(g.syncBytes, b)
			if len(g.syncBytes) >= len(endSync) && string(g.syncBytes[len(g.syncBytes)-len(endSync):]) == endSync {
				pending := g.syncBytes[:len(g.syncBytes)-len(endSync)]
				g.syncing, g.syncBytes = false, nil
				if err := g.feed(pending, false); err != nil {
					return err
				}
			}
			continue
		}
		if b == 0x18 || b == 0x1a {
			g.state = 0
			continue
		}
		switch g.state {
		case ']', 'P':
			switch {
			case b == 7 && g.state == ']', b == '\\' && g.stringEsc:
				g.state = 0
			case b == 27:
				g.stringEsc = true
			default:
				if g.stringEsc {
					g.stringBytes++
					g.stringEsc = false
				}
				g.stringBytes++
				if g.stringBytes > 4096 {
					return errors.New("control string too large")
				}
			}
		case '(':
			if b < 0x20 || b > 0x2f {
				g.state = 0
				if b < 0x30 || b > 0x7e {
					data = remaining
				}
			}
		case 27:
			g.state = 0
			switch b {
			case '[', ']', 'P':
				g.stringEsc, g.stringBytes = false, 0
				g.intermediates, g.separators = 0, 0
				g.state = b
				clear(g.params[:])
				g.private, g.hasDigit = 0, false
			case '7':
				c := g.cursor
				g.saved = &c
			case '8':
				g.restore()
			case 'D', 'E':
				g.wrap = false
				if b == 'E' {
					g.col = 0
				}
				g.advance()
			case 'M':
				g.wrap = false
				if g.row == g.top {
					g.scroll(g.top, g.bottom, 1, true)
				} else {
					g.row = max(0, g.row-1)
				}
			case 'H':
				g.tabs[g.col] = true
			case 'c':
				w, h := g.cols, g.rows
				*g = grid{}
				_ = g.resize(w, h)
			default:
				if b >= 0x20 && b <= 0x2f {
					g.state = '('
				}
			}
		case '[':
			switch {
			case (b == '?' || b == '>' || b == '<' || b == '=') && g.separators == 0 && !g.hasDigit && g.intermediates == 0:
				if g.private == 0 {
					g.private = b
				}
			case b >= '0' && b <= '9':
				g.hasDigit = true
				n := g.params[g.separators]
				g.params[g.separators] = min(65535, n*10+int(b-'0'))
			case b == ';' || b == ':':
				if g.separators == len(g.params)-1 {
					return errors.New("too many csi parameters")
				}
				g.separators++
				g.hasDigit = false
			case b >= 0x20 && b <= 0x2f:
				g.intermediates++
				if g.intermediates > 2 {
					return errors.New("too many csi intermediates")
				}
			case b >= 0x40 && b <= 0x7e:
				g.csi(b)
				g.state = 0
			default:
				g.state = 0
			}
		default:
			switch b {
			case 27:
				g.lastCol = -1
				g.state = 27
			case '\r':
				g.col, g.wrap, g.lastCol = 0, false, -1
			case '\n':
				g.col, g.wrap, g.lastCol = 0, false, -1
				g.advance()
			case '\b':
				g.col, g.wrap, g.lastCol = max(0, g.col-1), false, -1
			case '\t':
				g.tab(1, 1)
				g.lastCol = -1
			default:
				if b < 32 {
					g.lastCol = -1
					continue
				}
				if b < utf8.RuneSelf {
					if err := g.printable(string(rune(b))); err != nil {
						return err
					}
					continue
				}
				// Keep incomplete code points across tape frame boundaries.
				var buf [utf8.UTFMax]byte
				buf[0] = b
				n := 1 + copy(buf[1:], data)
				if !utf8.FullRune(buf[:n]) {
					g.encoding = append([]byte(nil), buf[:n]...)
					return nil
				}
				r, size := utf8.DecodeRune(buf[:n])
				data = data[size-1:]
				if err := g.printable(string(r)); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

func (g *grid) tab(n, step int) {
	g.wrap = false
	for ; n > 0; n-- {
		for {
			x := g.col + step
			if x < 0 || x >= g.cols {
				return
			}
			g.col = x
			if g.tabs[x] {
				break
			}
		}
	}
}

func (g *grid) restore() {
	if g.saved != nil {
		g.cursor = *g.saved
		g.col = min(g.cols-1, g.col)
		g.row = min(g.rows-1, g.row)
	}
}

func (g *grid) csi(final byte) {
	arg := func(i, def int) int {
		if i > g.separators || g.params[i] == 0 {
			return def
		}
		return g.params[i]
	}
	n := arg(0, 1)
	top, bottom := 0, g.rows-1
	if g.origin {
		top, bottom = g.top, g.bottom
	}
	switch final {
	case 'H', 'f':
		g.row = min(bottom, top+n-1)
		g.col = min(g.cols-1, arg(1, 1)-1)
		g.wrap = false
	case 'A', 'F':
		g.row = max(top, g.row-n)
		g.wrap = false
		if final == 'F' {
			g.col = 0
		}
	case 'B', 'E', 'e':
		g.row = min(bottom, g.row+n)
		g.wrap = false
		if final == 'E' {
			g.col = 0
		}
	case 'C', 'a':
		g.col = min(g.cols-1, g.col+n)
		g.wrap = false
	case 'D':
		g.col = max(0, g.col-n)
		g.wrap = false
	case 'G', 0x60:
		g.col = min(g.cols-1, n-1)
		g.wrap = false
	case 'd':
		g.row = min(g.rows-1, n-1)
		g.wrap = false
	case 'J', 'K':
		mode := arg(0, 0)
		switch mode {
		case 0:
			erase(g.lines[g.row], g.col, g.cols)
			if final == 'J' {
				for _, l := range g.lines[g.row+1:] {
					clear(l)
				}
			}
		case 1:
			erase(g.lines[g.row], 0, g.col+1)
			if final == 'J' {
				for _, l := range g.lines[:g.row] {
					clear(l)
				}
			}
		case 2:
			if final == 'J' {
				for _, l := range g.lines {
					clear(l)
				}
			} else {
				clear(g.lines[g.row])
			}
		}
	case '@', 'P':
		g.wrap = false
		g.shiftCells(n, final == '@')
	case 'X':
		g.wrap = false
		erase(g.lines[g.row], g.col, min(g.cols, g.col+n))
	case 'L', 'M':
		if g.row >= g.top && g.row <= g.bottom {
			g.wrap = false
			g.scroll(g.row, g.bottom, n, final == 'L')
		}
	case 'S', 'T':
		g.scroll(g.top, g.bottom, n, final == 'T')
	case 'I':
		g.tab(n, 1)
	case 'Z':
		g.tab(n, -1)
	case 'g':
		if arg(0, 0) == 0 {
			g.tabs[g.col] = false
		} else if n == 3 {
			clear(g.tabs)
		}
	case 'r':
		a, b := min(g.rows, n)-1, min(g.rows, arg(1, g.rows))-1
		if g.private == 0 && a < b {
			g.top, g.bottom = a, b
			g.col, g.row, g.wrap = 0, 0, false
			if g.origin {
				g.row = a
			}
		}
	case 's':
		c := g.cursor
		g.saved = &c
	case 'u':
		if g.private == 0 {
			g.restore()
		}
	case 'h', 'l':
		on := final == 'h'
		for i := 0; i <= g.separators; i++ {
			mode := arg(i, 0)
			if g.private != '?' {
				if g.private == 0 && mode == 4 {
					g.insert = on
				}
				continue
			}
			switch mode {
			case 6:
				g.origin = on
				g.col, g.row, g.wrap = 0, 0, false
				if on {
					g.row = g.top
				}
			case 7:
				g.autowrap = on
			case 25:
				g.visible = on
			case 47, 1047, 1049:
				if on && g.normal == nil {
					s := g.screen
					g.normal = &s
					g.screen = screen{autowrap: true, bottom: g.rows - 1, lines: make([][]string, g.rows)}
					for i := range g.lines {
						g.lines[i] = make([]string, g.cols)
					}
				} else if !on && g.normal != nil {
					g.screen = *g.normal
					g.normal = nil
				}
			case 2026:
				g.syncing = on
			}
		}
	}
}
