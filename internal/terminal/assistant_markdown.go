package terminal

import (
	"os"
	"strings"

	"github.com/charmbracelet/x/term"
)

// Keep each provider delta's rendered bytes together when repainting the composer.
// The agent retains the source Markdown for storage and future model requests.
type replyStream struct {
	first, chunks int
	terminal      *Terminal
	renderer      *MarkdownStream
	output        strings.Builder
	source        strings.Builder
}

func (t *Terminal) newReplyStream() *replyStream {
	s := &replyStream{terminal: t}
	theme := os.Getenv("GX_THEME")
	color := t.raw && os.Getenv("NO_COLOR") == "" && os.Getenv("TERM") != "dumb"
	s.renderer = NewMarkdownStream(&s.output, color, theme == "light" || theme == "fx-light", func() int {
		w, _, _ := term.GetSize(t.markdownOutput.Fd())
		return w
	})
	return s
}

func (s *replyStream) flush() {
	if s.output.Len() > 0 {
		t := s.terminal
		t.mu.Lock()
		if t.raw {
			if s.chunks == 0 {
				s.first = len(t.display.entries)
			}
			t.display.append(s.output.String(), nil)
			s.chunks++
		}
		t.printLocked(s.output.String())
		t.mu.Unlock()
		s.output.Reset()
	}
}

func (s *replyStream) push(text string) {
	if s.terminal.raw {
		s.source.WriteString(text)
	}
	s.renderer.Push(text)
	s.flush()
}

func (s *replyStream) finish() {
	s.renderer.Finish()
	s.flush()
	t := s.terminal
	t.mu.Lock()
	if s.chunks > 0 && len(t.display.entries) == s.first+s.chunks {
		// Interleaved notices stay in their original positions as literal output.
		var shown strings.Builder
		for _, e := range t.display.entries[s.first:] {
			shown.WriteString(e.shown)
		}
		source := s.source.String()
		color, light := s.renderer.color, s.renderer.light
		clear(t.display.entries[s.first:])
		t.display.entries = t.display.entries[:s.first]
		t.display.append(shown.String(), func(width int) string {
			var out strings.Builder
			renderer := NewMarkdownStream(&out, color, light, func() int { return width })
			renderer.Push(source)
			renderer.Finish()
			return out.String()
		})
	}
	t.mu.Unlock()
	s.source.Reset()
	s.chunks = 0
}

func (t *Terminal) replayAssistant(text string) {
	if t.markdownOutput == nil {
		t.print("assistant> " + text + "\n")
		return
	}
	t.print("assistant> ")
	s := t.newReplyStream()
	s.push(text)
	s.finish()
}
