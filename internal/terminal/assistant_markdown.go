package terminal

import (
	"os"
	"strings"

	"github.com/charmbracelet/x/term"
)

// Keep each provider delta's rendered bytes together when repainting the composer.
// The agent retains the source Markdown for storage and future model requests.
type replyStream struct {
	terminal *Terminal
	renderer *MarkdownStream
	output   strings.Builder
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
		s.terminal.printRendered(s.output.String())
		s.output.Reset()
	}
}

func (s *replyStream) push(text string) {
	s.renderer.Push(text)
	s.flush()
}
func (s *replyStream) finish() {
	s.renderer.Finish()
	s.flush()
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
