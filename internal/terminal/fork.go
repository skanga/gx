package terminal

import (
	"fmt"
	"strconv"
	"strings"
	"unicode"

	"gx/internal/model"
	"gx/internal/syntax"
)

func (t *Terminal) openForkPicker() *sessionPicker {
	p := &sessionPicker{label: "Fork"}
	for _, m := range t.Agent.Session.Messages() {
		if !m.IsForkPrompt() {
			continue
		}
		text := m.Content
		if len(m.Images) > 0 && strings.TrimSpace(text) == "" {
			text = "[image] " + m.Images[0].Name
		}
		p.items = append(p.items, pickerItem{text: text})
	}
	if len(p.items) == 0 {
		t.print("No prompts to fork from.\n")
		return nil
	}
	p.selected = len(p.items) - 1
	if !t.raw {
		t.print(fmt.Sprintf("Fork before a prompt (%d). Enter selects, Ctrl-C cancels.\n", len(p.items)))
	}
	p.showRows(t)
	return p
}
func (t *Terminal) forkBefore(index int, bringChildren bool) (model.Message, error) {
	source := t.Agent.Session.ID()
	next, draft, err := t.Agent.Session.ForkBeforeWithChildren(t.Storage, index, bringChildren)
	if err != nil {
		return model.Message{}, err
	}
	if err = t.activateSession(next, t.Model); err != nil {
		return model.Message{}, err
	}
	if err := t.clearSessionScreen(); err != nil {
		return model.Message{}, err
	}
	t.transcript()
	t.showSessionNotice("forked")
	t.print(fmt.Sprintf("Resume the original session with:\ngx --resume %s\n\n", source))
	// A saved API or editor prompt can exceed the interactive input limit.
	if len(draft.Content) > pasteLimit {
		return model.Message{}, nil
	}
	return draft, nil
}

// Prompt rows have no search field. An edit belongs to the source composer.
func (ev inputEvent) editsForkDraft() bool {
	if ev.submit || ev.notice != "" {
		return false
	}
	if ev.pasted {
		return ev.line != ""
	}
	switch ev.key {
	case 21, 22, 25, 31, deleteWordLeft, deleteWordRight, del, redoEdit, selectAll, insertNewline:
		return true
	}
	return ev.key >= ' ' && ev.key <= unicode.MaxRune && !unicode.IsControl(rune(ev.key))
}

func forkAnswer(ev inputEvent) (bring, answered bool) {
	if ev.pasted {
		return false, false
	}
	if ev.submit {
		switch strings.ToLower(strings.TrimSpace(ev.line)) {
		case "", "y", "yes":
			return true, true
		case "n", "no":
			return false, true
		}
	} else {
		switch ev.key {
		case '\r', 'y', 'Y':
			return true, true
		case 27, 'n', 'N':
			return false, true
		}
	}
	return false, false
}

// Format only the first three nonblank wrapped rows of each saved prompt.
func forkPromptPreview(prompt string, width int) string {
	width = max(1, width)
	if strings.Trim(prompt, " \r\t\n") == "" {
		prompt = "(empty prompt)"
	}
	var rows []string
	truncated := false
	for prompt != "" {
		line, rest, _ := strings.Cut(prompt, "\n")
		prompt = rest
		line = strings.Trim(line, " \t\r")
		if line == "" {
			continue
		}
		if len(rows) == 3 {
			truncated = true
			break
		}
		// More than three rows of cells cannot contribute to the preview.
		prefix := clipPanelText(line, 3*width+1)
		w := blockWriter{width: width}
		w.writeWords(clean(prefix))
		parts := strings.Split(w.out.String(), "\n")
		n := min(len(parts), 3-len(rows))
		rows = append(rows, parts[:n]...)
		if n < len(parts) || len(prefix) < len(line) {
			truncated = true
			break
		}
	}
	if truncated {
		i := len(rows) - 1
		rows[i] = strings.TrimRight(clipPanelText(rows[i], width-1), " \t") + "…"
	}
	return strings.Join(rows, "\n")
}

type forkLayout struct {
	width, first int
	lines        []string
	starts       []int
}

func layoutFork(items []pickerItem, width int) forkLayout {
	layout := forkLayout{width: width}
	if width <= 0 {
		width = 80
	}
	digits := len(strconv.Itoa(len(items)))
	indent := "  "
	gutter := digits + 2
	if width < 5 {
		indent = ""
	}
	margin := 0
	if width > 8 {
		margin = 1
	}
	if width-len(indent)-gutter-margin < 4 {
		gutter = 0
	}
	textWidth := max(1, width-len(indent)-gutter-margin)
	for i, item := range items {
		if i > 0 {
			layout.lines = append(layout.lines, "")
		}
		layout.starts = append(layout.starts, len(layout.lines))
		number := ""
		if gutter > 0 {
			number = fmt.Sprintf("%*d  ", digits, i+1)
		}
		for _, line := range strings.Split(forkPromptPreview(item.text, textWidth), "\n") {
			layout.lines = append(layout.lines, indent+number+line)
			number = strings.Repeat(" ", gutter)
		}
	}
	return layout
}

func forkPickerRows(items []pickerItem, width int) string {
	return strings.Join(layoutFork(items, width).lines, "\n") + "\n"
}

// Follow the selection at the edges of the viewport. A prompt can occupy
// three rows and the blank separators should never lead the visible list.
func (p *sessionPicker) forkRows(width, height int, palette syntax.Palette) []string {
	if width < 1 || height < 1 || p.selected < 0 || p.selected >= len(p.items) {
		return nil
	}
	if p.forkQuestion > 0 {
		return p.forkQuestionRows(width, height, palette)
	}
	if p.fork.width != width {
		p.fork = layoutFork(p.items, width)
	}
	f := &p.fork
	var rows []string
	if height >= 2 {
		title := fmt.Sprintf("Fork %d", len(p.items))
		header := palette.Paint("selected_completion", clipPanelText(title, width))
		const subtitle = "Select a prompt to fork before"
		if len(title)+2+len(subtitle) <= width {
			header += "  " + palette.Paint("dim", subtitle)
		}
		rows = append(rows, header)
	}
	if height >= 3 {
		rows = append(rows, "")
	}
	capacity := min(height-len(rows), len(f.lines))
	first, last := f.starts[p.selected], len(f.lines)
	if p.selected+1 < len(p.items) {
		last = f.starts[p.selected+1] - 1
	}
	f.first = min(first, len(f.lines)-capacity, max(f.first, last-capacity))
	if f.lines[f.first] == "" {
		f.first++
	}
	for i := f.first; i < f.first+capacity; i++ {
		if i >= len(f.lines) || f.lines[i] == "" {
			rows = append(rows, "")
			continue
		}
		line := f.lines[i]
		slot := "dim"
		if i >= first && i < last {
			slot = "selected_completion"
			if open, _ := palette.Style(slot, "", ""); open == "" && strings.HasPrefix(line, "  ") {
				line = "❯ " + line[2:]
			}
		}
		rows = append(rows, palette.Paint(slot, clipPanelText(line, width)))
	}
	return rows
}

func (p *sessionPicker) forkQuestionRows(width, height int, palette syntax.Palette) []string {
	question := strings.TrimSuffix(p.prefix(), " [Y/n] ")
	lines := strings.Split(forkPromptPreview(question, width), "\n")
	lines = lines[:min(len(lines), height)]
	var rows []string
	if room := height - len(lines); room > 0 {
		if room > 1 {
			rows = append(rows, palette.Paint("selected_completion", clipPanelText("Fork", width)))
			room--
		}
		preview := strings.Split(forkPromptPreview(p.items[p.selected].text, width), "\n")
		if len(preview) > room {
			preview = preview[:room]
			preview[room-1] = strings.TrimRight(clipPanelText(preview[room-1], width-1), " ") + "…"
		}
		if room >= len(preview)+2 {
			rows = append(rows, "")
		}
		for _, line := range preview {
			rows = append(rows, palette.Paint("dim", clipPanelText(line, width)))
		}
		if len(rows)+len(lines) < height {
			rows = append(rows, "")
		}
	}
	for _, line := range lines {
		rows = append(rows, palette.Paint("selected_completion", clipPanelText(line, width)))
	}
	return rows
}

func (p *sessionPicker) forkHint(width int) string {
	variants := []string{"↑↓ navigate     enter fork     esc close", "↑↓ navigate  enter fork  esc close", "↑↓ move  enter fork  esc", "enter fork  esc close", "enter esc"}
	if p.forkQuestion > 0 {
		variants = []string{"enter yes     n or esc no", "enter yes  n or esc no", "enter y  esc n", "enter esc"}
	}
	for _, hint := range variants {
		if blockWidth(hint) <= width {
			return hint
		}
	}
	return ""
}
