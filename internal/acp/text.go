package acp

import (
	"strings"
	"sync"
)

// Fallback notices share the assistant text stream. Track trailing line
// breaks across deltas so a notice occupies its own paragraph.
type editorText struct {
	mu          sync.Mutex
	update      func(object)
	breaks      int
	afterNotice bool
}

func (t *editorText) chunk(text string, notice bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	body := strings.TrimLeft(text, "\n")
	leading := len(text) - len(body)
	if notice {
		if body == "" {
			text = strings.Repeat("\n", min(leading, 2-t.breaks))
		} else {
			text = strings.Repeat("\n", 2-t.breaks) + body[:min(len(body), len(strings.TrimRight(body, "\n"))+2)]
		}
	} else if t.afterNotice && body != "" {
		text = strings.Repeat("\n", max(0, 2-t.breaks-leading)) + text
	}
	if text == "" {
		return
	}
	trailing := len(text) - len(strings.TrimRight(text, "\n"))
	if trailing == len(text) {
		t.breaks = min(2, t.breaks+trailing)
	} else {
		t.breaks = min(2, trailing)
		t.afterNotice = notice
	}
	t.update(object{"sessionUpdate": "agent_message_chunk", "content": object{"type": "text", "text": text}})
}
