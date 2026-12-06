package terminal

import (
	"fmt"
	"strings"

	"gx/internal/model"
)

func (t *Terminal) openForkPicker() *sessionPicker {
	p := &sessionPicker{label: "Fork"}
	for _, m := range t.Agent.Session.Messages() {
		if !m.IsForkPrompt() {
			continue
		}
		text := strings.Join(strings.Fields(m.Content), " ")
		if text == "" && len(m.Images) > 0 {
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
	t.transcript()
	t.print(fmt.Sprintf("Forked before prompt %d. Resume the source with gx --resume %s\n", index+1, source))
	return draft, nil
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
