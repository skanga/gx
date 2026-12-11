package terminal

import (
	"fmt"
	"strconv"
	"strings"
	"unicode"

	"gx/internal/model"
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
	t.print(fmt.Sprintf("Fork before a prompt (%d). Enter selects, Ctrl-C cancels.\n", len(p.items)))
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

func forkPickerRows(items []pickerItem, width int) string {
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
	var b strings.Builder
	for i, item := range items {
		if i != 0 {
			b.WriteByte('\n')
		}
		number := ""
		if gutter > 0 {
			number = fmt.Sprintf("%*d  ", digits, i+1)
		}
		for _, line := range strings.Split(forkPromptPreview(item.text, textWidth), "\n") {
			fmt.Fprintf(&b, "%s%s%s\n", indent, number, line)
			number = strings.Repeat(" ", gutter)
		}
	}
	return b.String()
}
