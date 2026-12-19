package diff

import (
	"context"
	"slices"
	"strings"
)

type reviewRow struct{ kind, text string }

func editLines(s string) []string {
	if s == "" {
		return nil
	}
	return strings.Split(strings.TrimSuffix(s, "\n"), "\n")
}

// Exact matching for small changes. The bounded LCS table uses fx's
// addition-first tie break during reverse traversal.
func computedReviewRows(ctx context.Context, old, next []string) []reviewRow {
	stride := len(next) + 1
	table := make([]uint16, (len(old)+1)*stride)
	for i, a := range old {
		if ctx.Err() != nil {
			return nil
		}
		for j, b := range next {
			at := (i+1)*stride + j + 1
			if a == b {
				table[at] = table[at-stride-1] + 1
			} else {
				table[at] = max(table[at-1], table[at-stride])
			}
		}
	}
	var rows []reviewRow
	for i, j := len(old), len(next); i > 0 || j > 0; {
		at := i*stride + j
		switch {
		case i > 0 && j > 0 && old[i-1] == next[j-1]:
			i--
			j--
			rows = append(rows, reviewRow{"context", old[i]})
		case j > 0 && (i == 0 || table[at-1] >= table[at-stride]):
			j--
			rows = append(rows, reviewRow{"addition", next[j]})
		default:
			i--
			rows = append(rows, reviewRow{"deletion", old[i]})
		}
	}
	slices.Reverse(rows)
	return rows
}

// ContextRun keeps the five lines nearest each adjacent change. Omitted
// counts the unchanged lines between Head and Tail.
type ContextRun struct {
	Head, Tail []string
	Omitted    int
}

func boundedContext(lines []string, preceding, following bool) ContextRun {
	head, tail := 0, len(lines)
	if preceding {
		head = min(5, tail)
	}
	if following {
		tail = max(head, tail-5)
	}
	return ContextRun{lines[:head], lines[tail:], tail - head}
}

func lineCount(text string) int {
	n := strings.Count(text, "\n")
	if text != "" && !strings.HasSuffix(text, "\n") {
		n++
	}
	return n
}

// popLast leaves the previous line's terminator in rest so a blank first
// line is distinguishable from the beginning of the file.
func popLast(text string) (line, rest string) {
	text = strings.TrimSuffix(text, "\n")
	i := strings.LastIndexByte(text, '\n') + 1
	return text[i:], text[:i]
}

// WalkReview visits changed lines and contiguous runs of context. For a context
// run it supplies both starting line numbers, whether changes precede and follow
// the run, and whether the bounded LCS calculation fit. All line numbers start at one.
func WalkReview(ctx context.Context, before, after string, change func(kind, text string, line int) bool, sameLines func(lines ContextRun, oldStart, newStart int, preceding, following, computed bool) bool) bool {
	if ctx.Err() != nil {
		return false
	}
	if before == after {
		return change("notice", "No content changes", 0)
	}
	oldLines, newLines := lineCount(before), lineCount(after)
	var beforeMarker, afterMarker string
	if oldLines > 0 && newLines > 0 && strings.HasSuffix(before, "\n") != strings.HasSuffix(after, "\n") {
		if strings.HasSuffix(before, "\n") {
			beforeMarker = "(trailing newline removed)"
		} else {
			afterMarker = "(trailing newline added)"
		}
	}
	oldCount, newCount := oldLines, newLines
	if beforeMarker != "" {
		oldCount++
	}
	if afterMarker != "" {
		newCount++
	}
	if oldCount+newCount <= 16384 && (oldCount+1)*(newCount+1) <= 1000000 {
		old, next := editLines(before), editLines(after)
		if beforeMarker != "" {
			old = append(old, beforeMarker)
		}
		if afterMarker != "" {
			next = append(next, afterMarker)
		}
		rows := computedReviewRows(ctx, old, next)
		if ctx.Err() != nil {
			return false
		}
		oldLine, newLine := 0, 0
		for i := 0; i < len(rows); {
			if ctx.Err() != nil {
				return false
			}
			if rows[i].kind != "context" {
				line := 0
				if rows[i].kind == "deletion" {
					oldLine++
					line = oldLine
				} else {
					newLine++
					line = newLine
				}
				if !change(rows[i].kind, rows[i].text, line) {
					return false
				}
				i++
				continue
			}
			start := i
			for i < len(rows) && rows[i].kind == "context" {
				i++
			}
			preceding, following := start > 0, i < len(rows)
			n := i - start
			if !sameLines(boundedContext(old[oldLine:oldLine+n], preceding, following), oldLine+1, newLine+1, preceding, following, true) {
				return false
			}
			oldLine += n
			newLine += n
		}
	} else {
		// Find common ends directly in the input. A file can contain millions
		// of short lines even within the mutation size limit.
		old, next := before, after
		prefix, suffix := 0, 0
		for old != "" && next != "" {
			if ctx.Err() != nil {
				return false
			}
			a, restOld, _ := strings.Cut(old, "\n")
			b, restNew, _ := strings.Cut(next, "\n")
			if a != b {
				break
			}
			old, next = restOld, restNew
			prefix++
		}
		prefixText := before[:len(before)-len(old)]
		prefixTail := make([]string, min(5, prefix))
		for i := len(prefixTail) - 1; i >= 0; i-- {
			prefixTail[i], prefixText = popLast(prefixText)
		}
		if !sameLines(ContextRun{Tail: prefixTail, Omitted: prefix - len(prefixTail)}, 1, 1, false, true, false) {
			return false
		}
		newEnd := next
		for old != "" && next != "" {
			if ctx.Err() != nil {
				return false
			}
			a, restOld := popLast(old)
			b, restNew := popLast(next)
			if a != b {
				break
			}
			old, next = restOld, restNew
			suffix++
		}
		suffixText := newEnd[len(next):]
		for _, middle := range []struct{ kind, text string }{{"deletion", old}, {"addition", next}} {
			text := middle.text
			for line := prefix + 1; text != ""; line++ {
				if ctx.Err() != nil {
					return false
				}
				row, rest, _ := strings.Cut(text, "\n")
				if !change(middle.kind, row, line) {
					return false
				}
				text = rest
			}
		}
		if beforeMarker != "" && !change("deletion", beforeMarker, oldLines+1) {
			return false
		}
		if afterMarker != "" && !change("addition", afterMarker, newLines+1) {
			return false
		}
		suffixHead := make([]string, min(5, suffix))
		for i := range suffixHead {
			suffixHead[i], suffixText, _ = strings.Cut(suffixText, "\n")
		}
		if !sameLines(ContextRun{Head: suffixHead, Omitted: suffix - len(suffixHead)}, oldLines-suffix+1, newLines-suffix+1, true, false, false) {
			return false
		}
	}
	return true
}
