package terminal

import (
	"fmt"
	"strings"

	"gx/internal/model"
	"gx/internal/syntax"
)

const stoppedQuestionRow = "● Couldn't ask you · gx stopped"

func (t *Terminal) showQuestionResult(status, result string) bool {
	if status != "completed" && status != "cancelled" {
		return false
	}
	color := t.colorEnabled()
	if status == "cancelled" || result == model.QuestionCancelled {
		mark := "▪"
		if color {
			mark = "\x1b[31m▪\x1b[0m"
		}
		t.printRendered(mark + " Cancelled\n")
		return true
	}
	batch := model.DecodeQuestionAnswers(result)
	if batch == nil {
		return false
	}
	width := 80
	if t.raw {
		if w, _, err := t.size(); err == nil && w > 0 {
			width = w
		}
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	palette := t.currentPalette(color)
	layout := func(w int) string { return questionTranscript(batch, w, color, t.displayPalette(palette)) }
	t.printWithLayoutLocked(layout(width), layout)
	return true
}

func questionMarkdown(raw string, width int, color bool, palette syntax.Palette) string {
	raw = safeMarkdownText(raw)
	if width < 4 {
		return raw
	}
	var out strings.Builder
	m := NewMarkdownStream(&out, color, palette, func() int { return width })
	m.Push(raw)
	m.Finish()
	if text := strings.TrimSuffix(out.String(), "\n"); strings.TrimSpace(text) != "" {
		return text
	}
	return raw
}

func questionTranscript(batch []model.QuestionAnswer, width int, color bool, palette syntax.Palette) string {
	var out strings.Builder
	m := MarkdownStream{out: &out, width: func() int { return width }}
	for i, pair := range batch {
		first := fmt.Sprintf("  %d) ", i+1)
		indent := strings.Repeat(" ", len(first))
		question := questionMarkdown(pair.Question, width-len(first), color, palette)
		for _, line := range strings.Split(question, "\n") {
			if blockWidth(line) > width-len(first) {
				line = strings.TrimRight(line, " \t")
			}
			if line != "" {
				m.writeBlock(first, indent, line)
			}
			out.WriteByte('\n')
			first = indent
		}
		answer := strings.TrimSuffix(safeMarkdownText(pair.Answer), "\n")
		for _, line := range strings.Split(answer, "\n") {
			if blockWidth(line) > width-len(indent) {
				line = strings.TrimRight(line, " \t")
			}
			if color && line != "" {
				line = "\x1b[2m" + line + "\x1b[0m"
			}
			m.writeBlock(indent, indent, line)
			out.WriteByte('\n')
		}
	}
	return out.String()
}
