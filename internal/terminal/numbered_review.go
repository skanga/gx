package terminal

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"gx/internal/model"
	"gx/internal/session/diff"
)

// Store a single line counter per contiguous run. A large file creation
// can have millions of short lines, but only the visible tail needs styling.
type reviewRun struct {
	start, last int
}

func (r *fileReview) setSource(edit model.Edit) (added, removed int) {
	var patch strings.Builder
	var previous byte
	appendLine := func(sign byte, number int, text string) {
		if len(r.runs) == 0 || sign != previous || number != r.runs[len(r.runs)-1].last+1 {
			r.runs = append(r.runs, reviewRun{start: patch.Len()})
		}
		r.runs[len(r.runs)-1].last = number
		previous = sign
		patch.WriteByte(sign)
		patch.WriteString(text)
		patch.WriteByte('\n')
	}
	change := func(kind, text string, line int) bool {
		switch kind {
		case "addition":
			appendLine('+', line, text)
			added++
		case "deletion":
			appendLine('-', line, text)
			removed++
		default:
			appendLine('!', 0, text)
		}
		return true
	}
	same := func(run diff.ContextRun, _, next int, _, _, _ bool) bool {
		for i, text := range run.Head {
			appendLine(' ', next+i, text)
		}
		if run.Omitted > 0 {
			appendLine('~', 0, fmt.Sprintf("%d unchanged lines ⋯", run.Omitted))
		}
		for i, text := range run.Tail {
			appendLine(' ', next+len(run.Head)+run.Omitted+i, text)
		}
		return true
	}
	diff.WalkReview(context.Background(), edit.Before, edit.After, change, same)
	r.patch = patch.String()
	return
}

func (r *fileReview) numberedRows(start int, line string) []string {
	if start < r.runs[r.run].start {
		r.run--
		r.number = r.runs[r.run].last
	}
	number := ""
	if r.number > 0 {
		number = strconv.Itoa(r.number)
		r.number--
	}
	sign := line[:1]
	style := r.styles.context
	switch sign {
	case "+":
		style = r.styles.added
	case "-":
		style = r.styles.removed
	case "~":
		sign = "⋯"
	case "!":
		sign = " "
	}
	// Keep at least two columns for the source even on narrow terminals.
	gutter := max(5, len(number)) + 5
	if r.width < gutter+2 {
		gutter = 2
	}
	if r.width < 4 {
		return wrapRows(sign+reviewText(line[1:]), r.width)
	}
	body := reviewText(line[1:])
	if style.word != "" {
		if other, ok := pairedReviewLine(r.patch, start); ok {
			body = style.highlight(body, reviewText(other))
		}
	}
	rows := wrapRows(body, max(1, r.width-gutter))
	filled := strings.Contains(style.lineEnd, "\x1b[49m")
	for i, part := range rows {
		prefix := ""
		if gutter > 2 {
			prefix = strings.Repeat(" ", gutter-2)
			if i == 0 && number != "" {
				prefix = strings.Repeat(" ", gutter-3-len(number)) + style.marker + number + style.markerEnd + " "
			}
		}
		if filled {
			prefix += style.line
		}
		if i == 0 {
			prefix += style.marker + sign + style.markerEnd
			if filled {
				prefix += style.line
			}
			prefix += " "
		} else {
			prefix += "  "
		}
		if !filled {
			prefix += style.line
		}
		if filled {
			part += style.line + strings.Repeat(" ", max(0, r.width-gutter-blockWidth(part)))
		}
		rows[i] = prefix + part + style.lineEnd
	}
	return rows
}

// A single source character can expand to an eight-byte Unicode escape.
// Allow room for every escape so approval never omits the end of a line.
func reviewText(s string) string { return model.SafeCallText(s, len(s)*8+3) }
