package terminal

import (
	"context"
	"strings"
	"unicode/utf8"
)

// The callback carries an authorization code. Keep it outside the conversation
// composer so history, completions, clipboard attachments and redraws never see it.
type loginInput struct {
	key      *hiddenKeyInput
	lines    chan string
	commands chan string
	pasted   bool
	draft    []byte
	tooLong  bool
}

func (p *loginInput) read(ctx context.Context) (string, error) {
	select {
	case line := <-p.lines:
		return line, nil
	case <-ctx.Done():
		return "", ctx.Err()
	}
}

func (p *loginInput) append(text string) {
	if len(text) > 16<<10-len(p.draft) {
		p.tooLong = true
	}
	if !p.tooLong {
		p.draft = append(p.draft, text...)
	}
}

func (p *loginInput) input(ev inputEvent) {
	switch {
	case ev.submit || ev.key == '\r' || ev.key == '\n':
		p.append(ev.line)
		if !p.tooLong {
			line := strings.TrimSpace(string(p.draft))
			if !ev.pasted && !p.pasted && p.commands != nil && (line == "/mcp list" || line == "/mcp list --json" || strings.HasPrefix(line, "/mcp logout ") || strings.HasPrefix(line, "/mcp remove ")) {
				select {
				case p.commands <- line:
				default:
				}
			} else if line != "" {
				select {
				case p.lines <- line:
				default:
				}
			}
		}
		clear(p.draft)
		p.draft = p.draft[:0]
		p.tooLong = false
		p.pasted = false
	case ev.pasted:
		p.pasted = true
		p.append(ev.line)
	case ev.key == 8 || ev.key == 127:
		_, n := utf8.DecodeLastRune(p.draft)
		clear(p.draft[len(p.draft)-n:])
		p.draft = p.draft[:len(p.draft)-n]
	case ev.key >= 32 && ev.key <= utf8.MaxRune:
		p.append(string(rune(ev.key)))
	}
}
