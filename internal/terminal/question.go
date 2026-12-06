package terminal

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/charmbracelet/x/term"
	"github.com/rivo/uniseg"

	"gx/internal/agent"
	"gx/internal/syntax"
)

type questionBatch struct {
	choicesOnly                 bool
	allowEmpty                  bool
	entries                     []agent.Question
	current                     int
	selected                    []int
	drafts                      []composer
	answers                     []string
	renderedPage, renderedWidth int
	questionText                string
	descriptions                []string
}

func (t *Terminal) askQuestions(ctx context.Context, entries []agent.Question) ([]string, error) {
	b := &questionBatch{entries: entries, selected: make([]int, len(entries)), drafts: make([]composer, len(entries)), answers: make([]string, len(entries))}
	answer, err := t.awaitQuestion(question{ctx: ctx, batch: b, response: make(chan string, 1)})
	if err != nil || answer == "" {
		return nil, err
	}
	return b.answers, nil
}

func (b *questionBatch) status() string {
	q := b.entries[b.current]
	var choices strings.Builder
	for i, opt := range q.Options {
		if choices.Len() > 1500 {
			choices.WriteString(" …")
			break
		}
		fmt.Fprintf(&choices, " [%d] %s", i+1, statusLine(opt.Label, 160))
	}
	if !b.choicesOnly {
		fmt.Fprintf(&choices, " [%d] Other (free text)", len(q.Options)+1)
	}
	head := fmt.Sprintf("Q%d of %d: ", b.current+1, len(b.entries))
	message := head + statusLine(q.Text, 2048-len(head)-choices.Len()) + choices.String()
	return blockedStatus("question", message)
}

// A numbered key confirms a listed choice. Other keeps its draft until Enter.
func (b *questionBatch) input(ev inputEvent) (finished, cancelled bool) {
	i := b.current
	opts := b.entries[i].Options
	count := len(opts)
	if !b.choicesOnly {
		count++
	}
	draft := &b.drafts[i]
	at := b.selected[i]
	switch {
	case ev.pasted:
		if at == len(opts) {
			draft.insertPaste(clean(ev.line), false)
		}
		return false, false
	case ev.submit:
		if ev.line != "" {
			if n, err := strconv.Atoi(ev.line); err == nil && n >= 1 && n <= count && at != len(opts) {
				at = n - 1
				b.selected[i] = at
				if at == len(opts) {
					return false, false
				}
			} else if b.choicesOnly {
				return false, false
			} else {
				at = len(opts)
				b.selected[i] = at
				draft.set(ev.line)
			}
		}
	case ev.key == 27 || ev.key == 3:
		return true, true
	case ev.key == '\t':
		b.current = (i + 1) % len(b.entries)
		return false, false
	case ev.key == up || ev.key == down:
		delta := 1
		if ev.key == up {
			delta = -1
		}
		b.selected[i] = (at + delta + count) % count
		return false, false
	case ev.key == '\n':
		return false, false
	case ev.key == '\r':
	case at == len(opts):
		draft.edit(ev.key)
		return false, false
	case ev.key >= '1' && ev.key <= '9' && ev.key < '1'+key(count):
		at = int(ev.key - '1')
		b.selected[i] = at
		if at == len(opts) {
			return false, false
		}
	default:
		return false, false
	}
	if at == len(opts) {
		answer := draft.expandedDraft()
		if !b.allowEmpty && strings.TrimSpace(answer) == "" {
			return false, false
		}
		b.answers[i] = answer
	} else {
		b.answers[i] = opts[at].Label
	}
	for step := 1; step <= len(b.entries); step++ {
		next := (i + step) % len(b.entries)
		if !b.allowEmpty && b.answers[next] == "" {
			b.current = next
			return false, false
		}
	}
	return true, false
}

func (t *Terminal) drawQuestion(b *questionBatch) {
	i := b.current
	q := b.entries[i]
	width, height := 80, 24
	if t.raw {
		if w, h, err := term.GetSize(t.fd); err == nil && w >= 2 && h >= 2 {
			width, height = w, h
		}
	}
	head := fmt.Sprintf("Q%d of %d: ", i+1, len(b.entries))
	if b.renderedWidth != width || b.renderedPage != i {
		if b.choicesOnly || b.allowEmpty {
			b.questionText = q.Text
		} else {
			b.questionText = questionMarkdown(q.Text, width-len(head)-1, false, syntax.Palette{})
		}
		b.descriptions = make([]string, len(q.Options))
		for n, opt := range q.Options {
			if opt.Description != "" {
				b.descriptions[n] = questionMarkdown(opt.Description, width-5, false, syntax.Palette{})
			}
		}
		b.renderedWidth, b.renderedPage = width, i
	}
	lines := strings.Split(head+b.questionText, "\n")
	optionStart := len(lines)
	selectedLine := 0
	for n := 0; n < len(q.Options) || n == len(q.Options) && !b.choicesOnly; n++ {
		label := "Other (free text)"
		desc := ""
		if n < len(q.Options) {
			label = q.Options[n].Label
			desc = b.descriptions[n]
		}
		marker := "  "
		if n == b.selected[i] {
			marker = "❯ "
			selectedLine = len(lines)
		}
		lines = append(lines, fmt.Sprintf("%s[%d] %s", marker, n+1, label))
		if desc != "" {
			for _, line := range strings.Split(desc, "\n") {
				lines = append(lines, "    "+line)
			}
		}
	}
	selectedOption := selectedLine
	freeform := b.selected[i] == len(q.Options)
	if !t.raw {
		t.print(strings.Join(lines, "\n") + "\nChoose a number or enter an answer: ")
		return
	}
	cursorColumn := 0
	if freeform {
		prefix := "Answer: "
		if width <= len(prefix)+1 {
			prefix = ""
		}
		text, back := b.drafts[i].viewport(width - 1 - len(prefix))
		lines = append(lines, prefix+text)
		selectedLine = len(lines) - 1
		cursorColumn = len(prefix) + uniseg.StringWidth(text) - back
	}
	var palette syntax.Palette
	if t.themePalette != nil {
		palette = *t.themePalette
	}
	var rows []string
	selectedRow := 0
	for j, line := range lines {
		if j == selectedLine {
			selectedRow = len(rows)
		}
		slot := ""
		if j >= optionStart {
			slot = "dim"
		}
		if j == selectedOption || freeform && j == selectedLine {
			slot = "selected_completion"
		}
		g := uniseg.NewGraphemes(line)
		var row strings.Builder
		cols := 0
		for g.Next() {
			if cols > 0 && cols+g.Width() > width-1 {
				rows = append(rows, palette.Paint(slot, row.String()))
				row.Reset()
				cols = 0
			}
			row.WriteString(g.Str())
			cols += g.Width()
		}
		rows = append(rows, palette.Paint(slot, row.String()))
	}
	n := min(len(rows), height-1)
	start := max(0, selectedRow-n+1)
	rows = rows[start : start+n]
	hint := "↑↓ choose · Enter confirm · Tab next question · Esc cancel"
	var c composer
	c.set(hint)
	c.cursor = 0
	hint, _ = c.viewport(width - 1)
	cursorRow := 0
	if freeform {
		cursorRow = selectedRow - start
	}
	t.drawPanelAt(append(rows, palette.Paint("dim", hint)), cursorRow, cursorColumn, width, height)
}
