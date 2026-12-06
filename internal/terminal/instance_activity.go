package terminal

import (
	"fmt"
	"strings"

	"gx/internal/agent"
)

// Each worker publishes only waits that actually reach its terminal.
type instanceActivity struct {
	childOnScreen       bool
	rootWait, childWait string
	childCount          int
	ended               uint64
	sessionID           string
}

func (i *terminalInstance) reportActivity(sessionID string, childOnScreen bool, ended uint64, children []agent.ActiveSubagent, waiting *question, pending []question) {
	state := instanceActivity{sessionID: sessionID, ended: ended, childOnScreen: childOnScreen}
	observe := func(q *question) {
		if q == nil || q.ctx.Err() != nil {
			return
		}
		kind := "needs you"
		if q.approval != nil {
			kind = "needs approval"
		} else if q.batch != nil {
			kind = "has a question"
		}
		name := q.agentName
		if q.childID != "" && q.childID != sessionID {
			for _, child := range children {
				if child.ID == q.childID {
					name = child.Name
					break
				}
			}
		}
		if name == "" {
			state.rootWait = kind
			return
		}
		state.childCount++
		state.childWait = clean(name) + " " + kind
	}
	observe(waiting)
	for idx := range pending {
		observe(&pending[idx])
	}
	h := i.host
	h.mu.Lock()
	defer h.mu.Unlock()
	if i.activity == state {
		return
	}
	shown := h.active == i && !childOnScreen
	if h.menu {
		shown = h.previewRoot == i
	}
	if shown || i.activity.sessionID != sessionID {
		i.finished = false
	} else if ended != i.activity.ended {
		i.finished = true
	}
	i.activity = state
	if h.active != nil && h.active != i {
		select {
		case h.active.notice <- struct{}{}:
		default:
		}
	}
}

// Add waits from other instances to the selected conversation's own note.
func (t *Terminal) hiddenActivity(selected string) agent.ActivityNote {
	note := t.Agent.HiddenActivity(selected)
	if t.instance == nil {
		return note
	}
	h := t.instance.host
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.active != t.instance || len(h.rows) < 2 {
		return note
	}
	var finished int
	var first string
	for n, row := range h.rows {
		if row == t.instance {
			if selected != "" && selected != row.activity.sessionID {
				if strings.HasPrefix(note.Text, "main ") {
					note.Text = fmt.Sprintf("gx %d %s", n+1, strings.TrimPrefix(note.Text, "main "))
				}
				if row.finished {
					if finished == 0 {
						first = fmt.Sprintf("gx %d", n+1)
					}
					finished++
				}
			}
			continue
		}
		if wait := row.activity.rootWait; wait != "" {
			note.AttentionCount++
			note.Text = fmt.Sprintf("gx %d %s", n+1, wait)
		}
		if row.activity.childCount > 0 {
			note.AttentionCount += row.activity.childCount
			note.Text = row.activity.childWait
		}
		if row.finished {
			if finished == 0 {
				first = fmt.Sprintf("gx %d", n+1)
			}
			finished++
		}
	}
	switch {
	case note.AttentionCount > 1:
		note.Text = fmt.Sprintf("%d agents require attention", note.AttentionCount)
	case note.AttentionCount == 0 && finished == 1:
		note.Text = first + " finished"
	case note.AttentionCount == 0 && finished > 1:
		note.Text = fmt.Sprintf("%s and %d more finished", first, finished-1)
	}
	note.NeedsAttention = note.AttentionCount > 0
	return note
}
