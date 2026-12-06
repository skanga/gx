package terminal

import (
	"io"
	"strings"

	"github.com/rivo/uniseg"
)

// The Markdown renderer emits only SGR styles and OSC 8 hyperlinks. Treat
// their bytes as a single zero-width token, including spaces in a URL.
func terminalCell(s string) (string, int) {
	if strings.HasPrefix(s, "\x1b[") {
		if i := strings.IndexByte(s, 'm'); i >= 0 {
			return s[:i+1], 0
		}
	}
	if strings.HasPrefix(s, "\x1b]8;") {
		if i := strings.Index(s, "\x1b\\"); i >= 0 {
			return s[:i+2], 0
		}
	}
	cluster, _, width, _ := uniseg.FirstGraphemeClusterInString(s, -1)
	return cluster, width
}

func blockWidth(s string) int {
	width := 0
	for len(s) > 0 {
		cell, w := terminalCell(s)
		if cell == "\t" {
			w = 8 - width%8
		}
		width += w
		s = s[len(cell):]
	}
	return width
}

type blockWriter struct {
	out           strings.Builder
	width, column int
	continuation  string
	indent        int
	styles, link  string
}

const closeBlockLink = "\x1b]8;;\x1b\\"

func (b *blockWriter) newline(nextWidth int) {
	if b.link != "" {
		b.out.WriteString(closeBlockLink)
	}
	if b.styles != "" {
		b.out.WriteString("\x1b[0m")
	}
	b.out.WriteString("\n")
	b.column = 0
	if b.indent+nextWidth <= b.width {
		b.out.WriteString(b.continuation)
		b.column = b.indent
	}
	b.out.WriteString(b.styles)
	b.out.WriteString(b.link)
}

func (b *blockWriter) writeCells(s string) {
	for s != "" {
		cell, w := terminalCell(s)
		s = s[len(cell):]
		switch {
		case strings.HasPrefix(cell, "\x1b["):
			switch cell {
			case "\x1b[0m", "\x1b[22m", "\x1b[39m":
				b.styles = ""
			default:
				b.styles += cell
			}
		case cell == closeBlockLink:
			b.link = ""
		case strings.HasPrefix(cell, "\x1b]8;"):
			b.link = cell
		case cell == "\t":
			if b.column >= b.width {
				b.newline(1)
			}
			w = min(8-b.column%8, b.width-b.column)
			cell = strings.Repeat(" ", w)
		}
		if b.column > 0 && b.column+w > b.width {
			b.newline(w)
		}
		b.out.WriteString(cell)
		b.column += w
	}
}

func (m *MarkdownStream) writeBlock(first, continuation, body string) {
	if first == "" && continuation == "" {
		io.WriteString(m.out, body)
		return
	}
	b := blockWriter{width: m.columns(), continuation: continuation, indent: blockWidth(continuation)}
	b.writeCells(first)
	b.writeWords(body)
	io.WriteString(m.out, b.out.String())
}

func (b *blockWriter) writeWords(body string) {
	hasWord := false
	for body != "" {
		rest := strings.TrimLeft(body, " \t")
		separator := body[:len(body)-len(rest)]
		offset, wordWidth, firstWidth := 0, 0, 0
		for offset < len(rest) && rest[offset] != ' ' && rest[offset] != '\t' {
			cell, w := terminalCell(rest[offset:])
			offset += len(cell)
			wordWidth += w
			if firstWidth == 0 {
				firstWidth = w
			}
		}
		word := rest[:offset]
		gap := 0
		for _, c := range separator {
			if c == '\t' {
				gap += 8 - (b.column+gap)%8
			} else {
				gap++
			}
		}
		if hasWord && wordWidth > 0 && b.column+gap+wordWidth > b.width {
			// Drop the separator when it lands on the boundary, including
			// before a long word that must split across successive rows.
			if wordWidth <= b.width-b.indent || b.column+gap+firstWidth > b.width {
				b.newline(firstWidth)
				separator = ""
			}
		}
		b.writeCells(separator)
		b.writeCells(word)
		hasWord = hasWord || wordWidth > 0
		body = rest[offset:]
	}
}
