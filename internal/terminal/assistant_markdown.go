package terminal

import (
	"fmt"
	"os"
	"strings"

	"github.com/charmbracelet/x/term"
)

// Keep each provider delta's rendered bytes together when repainting the composer.
// The agent retains the source Markdown for storage and future model requests.
type replyStream struct {
	generation    uint64
	terminal      *Terminal
	renderer      *MarkdownStream
	output        strings.Builder
	source, shown strings.Builder
	prefix        string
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
			if s.shown.Len() == 0 {
				s.generation = t.outputGeneration
			}
			s.shown.WriteString(s.output.String())
			t.lastReply = nil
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
	if s.generation == t.outputGeneration && s.shown.Len() > 0 {
		width, _, _ := term.GetSize(t.fd)
		t.lastReply = &displayedReply{source: s.source.String(), shown: s.prefix + s.shown.String(), prefix: s.prefix, width: width}
	}
	t.mu.Unlock()
	s.source.Reset()
	s.shown.Reset()
}

func (t *Terminal) replayAssistant(text string) {
	if t.markdownOutput == nil {
		t.print("assistant> " + text + "\n")
		return
	}
	t.print("assistant> ")
	s := t.newReplyStream()
	s.prefix = "assistant> "
	s.push(text)
	s.finish()
}

// Retain the reply immediately above the composer. Terminal scrollback belongs
// to the emulator, so redraw only the rows that are still on screen.
type displayedReply struct {
	source, shown, prefix string
	width                 int
}

func replyRows(body string, width int) []string {
	lines := strings.Split(strings.TrimSuffix(body, "\n"), "\n")
	var rows []string
	for _, line := range lines {
		b := blockWriter{width: width}
		b.writeCells(line)
		rows = append(rows, strings.Split(b.out.String(), "\n")...)
	}
	return rows
}

func (t *Terminal) resizeReply() {
	t.mu.Lock()
	defer t.mu.Unlock()
	r := t.lastReply
	if !t.raw || r == nil || r.source == "" {
		return
	}
	width, height, err := term.GetSize(t.fd)
	if err != nil || width < 1 || height < 2 || width == r.width {
		return
	}
	s := t.newReplyStream()
	s.renderer.width = func() int { return width }
	s.renderer.Push(r.source)
	s.renderer.Finish()
	body := r.prefix + s.output.String()
	r.width = width
	if body == r.shown {
		return
	}
	oldRows := replyRows(r.shown, width)
	rows := replyRows(body, width)
	t.eraseFrame()
	t.frameAbove = 0
	t.frame = ""
	fmt.Fprintf(t.Out, "\x1b[%dA\r\x1b[J", min(len(oldRows), height-1))
	visible := rows[max(0, len(rows)-(height-1)):]
	fmt.Fprint(t.Out, strings.Join(visible, "\r\n"), "\r\n")
	r.shown = strings.Join(visible, "\n") + "\n"
}
