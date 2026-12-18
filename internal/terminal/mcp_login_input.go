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
	case ev.submit || ev.key == '\r':
		p.append(ev.line)
		if !p.tooLong {
			line := strings.TrimSpace(string(p.draft))
			if !ev.pasted && !p.pasted && p.commands != nil && strings.HasPrefix(line, "/mcp ") {
				if command := loginCommand(line); command != "" {
					select {
					case p.commands <- command:
					default:
					}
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

// The login runtime compares a verb and an exact name while waiting for a
// callback. Decode a quoted target only after excluding pasted input.
func loginCommand(line string) string {
	args, err := commandArgs(line)
	if err != nil || len(args) < 2 || args[0] != "/mcp" {
		return ""
	}
	switch args[1] {
	case "list":
		if len(args) == 2 || len(args) == 3 && args[2] == "--json" {
			return strings.Join(args, " ")
		}
	case "logout", "remove":
		if len(args) == 3 && !strings.HasPrefix(args[2], "-") {
			return strings.Join(args, " ")
		}
	}
	return ""
}
