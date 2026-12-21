package terminal

import (
	"strings"

	"gx/internal/syntax"
)

type reviewStyles struct{ added, removed, context reviewStyle }

type reviewStyle struct {
	marker, markerEnd string
	line, lineEnd     string
	word, wordEnd     string
}

func fileReviewStyles(p syntax.Palette) reviewStyles {
	style := func(slot string) reviewStyle {
		var s reviewStyle
		s.marker, s.markerEnd = p.Style(slot+"_marker", "", "")
		s.line, s.lineEnd = p.Style(slot, "", "")
		s.word, s.wordEnd = p.Style(slot+"_word", "", "")
		return s
	}
	neutral := reviewStyle{}
	neutral.marker, neutral.markerEnd = p.Style("statusline", "", "")
	neutral.line, neutral.lineEnd = p.Style("dim", "", "")
	return reviewStyles{style("diff_added"), style("diff_removed"), neutral}
}

func (s reviewStyle) paint(patch string, start int, text string) string {
	if s == (reviewStyle{}) {
		return text
	}
	marker, body := text[:1], text[1:]
	if s.word != "" {
		if other, ok := pairedReviewLine(patch, start); ok {
			body = s.highlight(body, clean(other))
		}
	}
	return s.marker + marker + s.markerEnd + s.line + body + s.lineEnd
}

func (s reviewStyle) highlight(body, other string) string {
	lo, hi := reviewSpan(body, other)
	if lo >= hi {
		return body
	}
	return body[:lo] + s.word + body[lo:hi] + s.wordEnd + s.line + body[hi:]
}

// Match adjacent runs of up to 16 removals and equally many additions,
// as in fx/src/core/output/diff.zig. Look past the visible rows without
// splitting or retaining an entire patch for a one-screen approval.
func pairedReviewLine(patch string, start int) (string, bool) {
	const limit = 16
	// Find the first removal in the block containing start.
	first := start
	for n := 0; first > 0; n++ {
		prev := strings.LastIndexByte(patch[:first-1], '\n') + 1
		if patch[prev] != '-' && !(patch[first] == '+' && patch[prev] == '+') {
			break
		}
		if n >= 2*limit-1 {
			return "", false
		}
		first = prev
	}
	var lines [2 * limit]string
	pos, index, total := first, -1, 0
	for _, kind := range []byte{'-', '+'} {
		count := 0
		for pos < len(patch) && patch[pos] == kind {
			if count == limit {
				return "", false
			}
			if pos == start {
				index = total
			}
			line, tail, _ := strings.Cut(patch[pos+1:], "\n")
			lines[total] = line
			total++
			count++
			pos = len(patch) - len(tail)
		}
		if count == 0 || kind == '+' && count*2 != total {
			return "", false
		}
	}
	if index < 0 {
		return "", false
	}
	return lines[(index+total/2)%total], true
}

// Expand a byte-level difference to complete display cells. Styling part
// of a combining sequence would change the width of the rendered line.
func reviewSpan(text, other string) (int, int) {
	lo, hi := 0, len(text)
	for lo < min(hi, len(other)) && text[lo] == other[lo] {
		lo++
	}
	for j := len(other); hi > lo && j > lo && text[hi-1] == other[j-1]; j-- {
		hi--
	}
	if hi <= lo {
		return 0, 0
	}
	for pos := 0; pos < hi; {
		cell, _ := terminalCell(text[pos:])
		end := pos + len(cell)
		if pos < lo && end > lo {
			lo = pos
		}
		if end > hi {
			hi = end
		}
		pos = end
	}
	if lo == 0 && hi == len(text) {
		return 0, 0
	}
	return lo, hi
}

// paintPatch renders saved edits without interpreting file contents as
// terminal controls. Only lines inside a unified diff hunk have +/- markers.
func paintPatch(raw string, palette syntax.Palette) string {
	patch := clean(raw)
	styles := fileReviewStyles(palette)
	if styles == (reviewStyles{}) {
		return patch
	}
	var out strings.Builder
	hunk := false
	for pos := 0; pos < len(patch); {
		line, tail, newline := strings.Cut(patch[pos:], "\n")
		switch {
		case strings.HasPrefix(line, "@@ "):
			hunk = true
		case hunk && strings.HasPrefix(line, "+"):
			line = styles.added.paint(patch, pos, line)
		case hunk && strings.HasPrefix(line, "-"):
			line = styles.removed.paint(patch, pos, line)
		case !strings.HasPrefix(line, " ") && !strings.HasPrefix(line, "\\"):
			hunk = false
		}
		out.WriteString(line)
		if newline {
			out.WriteByte('\n')
		}
		pos = len(patch) - len(tail)
	}
	return out.String()
}
