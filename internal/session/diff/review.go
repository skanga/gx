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

// WalkReview visits changed lines and contiguous runs of context. For a context
// run it supplies both starting line numbers, whether changes precede and follow
// the run, and whether the bounded LCS calculation fit. All line numbers start at one.
func WalkReview(ctx context.Context, before, after string, change func(kind, text string, line int) bool, sameLines func(lines []string, oldStart, newStart int, preceding, following, computed bool) bool) bool {
	if ctx.Err() != nil {
		return false
	}
	if before == after {
		return change("notice", "No content changes", 0)
	}
	old := editLines(before)
	if ctx.Err() != nil {
		return false
	}
	next := editLines(after)
	var beforeMarker, afterMarker string
	if len(old) > 0 && len(next) > 0 && strings.HasSuffix(before, "\n") != strings.HasSuffix(after, "\n") {
		if strings.HasSuffix(before, "\n") {
			beforeMarker = "(trailing newline removed)"
		} else {
			afterMarker = "(trailing newline added)"
		}
	}
	oldCount, newCount := len(old), len(next)
	if beforeMarker != "" {
		oldCount++
	}
	if afterMarker != "" {
		newCount++
	}
	if oldCount+newCount <= 16384 && (oldCount+1)*(newCount+1) <= 1000000 {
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
			var same []string
			for i < len(rows) && rows[i].kind == "context" {
				same = append(same, rows[i].text)
				i++
			}
			if !sameLines(same, oldLine+1, newLine+1, start > 0, i < len(rows), true) {
				return false
			}
			oldLine += len(same)
			newLine += len(same)
		}
	} else {
		// fx's large-file fallback retains the common ends and shows all
		// deletions and additions between them.
		prefix := 0
		for prefix < min(len(old), len(next)) && old[prefix] == next[prefix] {
			if ctx.Err() != nil {
				return false
			}
			prefix++
		}
		suffix := 0
		for suffix < min(len(old), len(next))-prefix && old[len(old)-1-suffix] == next[len(next)-1-suffix] {
			if ctx.Err() != nil {
				return false
			}
			suffix++
		}
		if !sameLines(old[:prefix], 1, 1, false, true, false) {
			return false
		}
		for i, s := range old[prefix : len(old)-suffix] {
			if ctx.Err() != nil || !change("deletion", s, prefix+i+1) {
				return false
			}
		}
		for i, s := range next[prefix : len(next)-suffix] {
			if ctx.Err() != nil || !change("addition", s, prefix+i+1) {
				return false
			}
		}
		if beforeMarker != "" && !change("deletion", beforeMarker, len(old)+1) {
			return false
		}
		if afterMarker != "" && !change("addition", afterMarker, len(next)+1) {
			return false
		}
		if !sameLines(next[len(next)-suffix:], len(old)-suffix+1, len(next)-suffix+1, true, false, false) {
			return false
		}
	}
	return true
}
