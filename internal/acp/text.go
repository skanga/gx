package acp

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"unicode/utf8"
)

var fallbackMessageID atomic.Uint64

func newMessageID() string {
	var id [16]byte
	if _, err := rand.Read(id[:]); err != nil {
		return fmt.Sprintf("%032x", fallbackMessageID.Add(1))
	}
	return hex.EncodeToString(id[:])
}

// Fallback notices share the assistant text stream. Track trailing line
// breaks across deltas so a notice occupies its own paragraph.
type editorText struct {
	mu          sync.Mutex
	update      func(object)
	breaks      int
	afterNotice bool
	messageID   string
	noticeID    bool
}

func (t *editorText) finish() {
	t.mu.Lock()
	t.messageID = ""
	t.mu.Unlock()
}

func (t *editorText) chunk(text string, notice bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	text = plainEditorText(text)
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
	if t.messageID == "" || t.noticeID != notice {
		t.messageID, t.noticeID = newMessageID(), notice
	}
	t.update(object{"sessionUpdate": "agent_message_chunk", "messageId": t.messageID, "content": object{"type": "text", "text": text}})
}

// Convert OSC-8 links to Markdown and remove terminal escape sequences.
func plainEditorText(text string) string {
	if !strings.ContainsRune(text, '\x1b') {
		return text
	}
	var out strings.Builder
	var target string
	closeLink := func() {
		if target != "" {
			out.WriteString("](" + target + ")")
			target = ""
		}
	}
	for {
		before, rest, ok := strings.Cut(text, "\x1b")
		out.WriteString(before)
		if !ok || rest == "" {
			break
		}
		end := 0
		switch rest[0] {
		case '[':
			end = 1
			for end < len(rest) {
				c := rest[end]
				end++
				if c >= '@' && c <= '~' {
					break
				}
			}
		case ']':
			end = 1
			for end < len(rest) && rest[end] != '\a' && !strings.HasPrefix(rest[end:], "\x1b\\") {
				end++
			}
			if body, ok := strings.CutPrefix(rest[:end], "]8;"); ok {
				if _, uri, ok := strings.Cut(body, ";"); ok {
					if uri == "" {
						closeLink()
					} else if target == "" {
						out.WriteByte('[')
						target = uri
					}
				}
			}
			if end < len(rest) {
				if rest[end] == '\a' {
					end++
				} else {
					end += 2
				}
			}
		default:
			if rest[0] >= 0x20 && rest[0] <= 0x2f {
				for end < len(rest) && rest[end] >= 0x20 && rest[end] <= 0x2f {
					end++
				}
				if end < len(rest) && rest[end] >= 0x30 && rest[end] <= 0x7e {
					end++
				}
			} else if rest[0] < utf8.RuneSelf {
				end = 1
			}
		}
		text = rest[end:]
	}
	closeLink()
	return out.String()
}
