package acp

import (
	"strings"
	"sync"
	"unicode/utf8"
)

// A turn owns the progress stream even when a command has already yielded.
// Only incomplete UTF-8 characters survive a write, separately for each pipe.
type shellOutputProgress struct {
	mu     sync.Mutex
	update func(object)
	tails  map[string][2]string
}

func (p *shellOutputProgress) WriteOutput(id string, stderr bool, data []byte) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.update == nil {
		return
	}
	stream := 0
	if stderr {
		stream = 1
	}
	tails := p.tails[id]
	text, pending := commandText(tails[stream]+string(data), false)
	tails[stream] = pending
	if tails == [2]string{} {
		delete(p.tails, id)
	} else {
		p.tails[id] = tails
	}
	if text != "" {
		p.send(id, plainEditorText(text))
	}
}

func (p *shellOutputProgress) send(id, text string) {
	p.update(object{"sessionUpdate": "tool_call_update", "toolCallId": id,
		"content": []object{{"type": "content", "content": object{"type": "text", "text": text}}}})
}

func (p *shellOutputProgress) FinishOutput(id string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.flush(id)
}

func (p *shellOutputProgress) flush(id string) {
	for _, tail := range p.tails[id] {
		if tail != "" {
			text, _ := commandText(tail, true)
			p.send(id, text)
		}
	}
	delete(p.tails, id)
}

func (p *shellOutputProgress) Close() {
	p.mu.Lock()
	defer p.mu.Unlock()
	for id := range p.tails {
		p.flush(id)
	}
	p.update = nil
}

func commandText(raw string, final bool) (text, pending string) {
	if utf8.ValidString(raw) {
		return raw, ""
	}
	const hex = "0123456789abcdef"
	var b strings.Builder
	for len(raw) > 0 {
		if !final && !utf8.FullRuneInString(raw) {
			return b.String(), strings.Clone(raw)
		}
		r, size := utf8.DecodeRuneInString(raw)
		if r == utf8.RuneError && size == 1 {
			b.WriteString(`\x`)
			b.WriteByte(hex[raw[0]>>4])
			b.WriteByte(hex[raw[0]&15])
		} else {
			b.WriteString(raw[:size])
		}
		raw = raw[size:]
	}
	return b.String(), ""
}
