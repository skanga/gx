package terminal

import (
	"fmt"
	"gx/internal/syntax"
	"strings"
)

type commandRow struct {
	phrase, reason string
	shorter        []string
}

// Keep the plain diagnostic separate from its color so a narrow window
// never clips inside an escape sequence. A retry replaces the same row.
func (g *toolGroup) commandRow(index int, phrase, name, command, detail string) string {
	reason := statusLine(detail, 160)
	if reason == "" {
		delete(g.diagnostics, index)
		return phrase
	}
	row := commandRow{phrase: phrase, reason: reason}
	if strings.Contains(name, ", ") && command != "" {
		steps := shellStepList{functions: map[string]bool{}, variables: map[string]string{}}
		steps.parse(command, 0)
		for n := len(steps.steps) - 1; n > 0; n-- {
			label := fmt.Sprintf("%s +%d more", strings.Join(steps.steps[:n], ", "), steps.count-n)
			row.shorter = append(row.shorter, strings.Replace(phrase, name, label, 1))
		}
	}
	if g.diagnostics == nil {
		g.diagnostics = map[int]commandRow{}
	}
	g.diagnostics[index] = row
	return phrase + " · " + g.palette.Paint("tool_stderr", reason)
}

func clipCommandText(s string, width int) string {
	if width <= 0 {
		return ""
	}
	if blockWidth(s) <= width {
		return s
	}
	return clipPanelText(s, width-1) + "…"
}

func (r commandRow) fit(marker, mark string, width int, palette syntax.Palette) string {
	if r.reason == "" {
		phrase := marker + r.phrase
		for _, shorter := range r.shorter {
			if blockWidth(phrase+mark) <= width {
				break
			}
			phrase = marker + shorter
		}
		return clipCommandText(phrase, width-blockWidth(mark)) + mark
	}
	const separator = " · "
	const minReason = 8
	if width <= 2*blockWidth(mark) {
		return clipCommandText(marker+r.phrase+mark, width)
	}
	budget := width - blockWidth(mark)
	phrase := marker + r.phrase
	want := blockWidth(separator) + blockWidth(r.reason)
	for _, shorter := range r.shorter {
		if blockWidth(phrase)+want <= budget {
			break
		}
		phrase = marker + shorter
	}
	remaining := budget - blockWidth(phrase) - blockWidth(separator)
	if remaining < minReason {
		return clipCommandText(marker+r.phrase, budget) + mark
	}
	return phrase + separator + palette.Paint("tool_stderr", clipCommandText(r.reason, remaining)) + mark
}

// Capture row positions at publication, before a later retry or background
// update can change this group. Other layouts preserve the number of lines.
func (g toolGroup) commandLayout(shown string, other func(int) string) func(int) string {
	rows := map[int]commandRow{}
	line := 0
	if len(g.rows) > 1 {
		line++
	}
	for i, raw := range g.rows {
		if batch, ok := g.batches[i]; ok {
			rows[line] = batch.batchRow()
		} else if r, ok := g.diagnostics[i]; ok {
			rows[line] = r
		}
		line += 1 + strings.Count(raw, "\n")
	}
	mark := ""
	if len(g.rows) == 1 && g.command.runs > 1 && g.command.lastFailed {
		mark = " ✗"
	} else if len(g.rows) == 1 && len(g.command.steps) > 0 && g.failedRows == 0 && g.ran {
		mark = " ✓"
	}
	palette := g.palette
	return func(width int) string {
		text := shown
		if other != nil {
			text = other(width)
		}
		if width <= 0 {
			return text
		}
		lines := strings.Split(text, "\n")
		for i, row := range rows {
			marker, _, _ := strings.Cut(lines[i], " ")
			lines[i] = row.fit(marker+" ", mark, width, palette)
		}
		return strings.Join(lines, "\n")
	}
}
