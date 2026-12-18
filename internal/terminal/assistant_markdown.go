package terminal

import (
	"io"
	"os"
	"strings"
)

// Keep each provider delta's rendered bytes together when repainting the composer.
// The agent retains the source Markdown for storage and future model requests.
type replyStream struct {
	first, chunks int
	interleaved   bool
	terminal      *Terminal
	renderer      *MarkdownStream
	output        strings.Builder
	source        strings.Builder
}

func (t *Terminal) colorEnabled() bool {
	return t.raw && os.Getenv("NO_COLOR") == "" && os.Getenv("TERM") != "dumb"
}

func (t *Terminal) newReplyStream() *replyStream {
	s := &replyStream{terminal: t}
	color := t.colorEnabled()
	s.renderer = NewMarkdownStream(&s.output, color, t.currentPalette(color), func() int {
		w, _, _ := t.size()
		return w
	})
	return s
}

func (s *replyStream) flush() {
	if s.output.Len() > 0 {
		t := s.terminal
		if t.raw {
			if s.chunks == 0 {
				s.first = len(t.display.entries)
			} else if len(t.display.entries) != s.first+s.chunks {
				s.interleaved = true
			}
			t.display.append(s.output.String(), nil)
			s.chunks++
		}
		t.printLocked(s.output.String())
		s.output.Reset()
	}
}

func (s *replyStream) push(text string) {
	s.terminal.mu.Lock()
	defer s.terminal.mu.Unlock()
	if text != "" {
		s.terminal.flushGroupLocked()
	}
	if s.terminal.raw {
		s.terminal.activeReply = s
		s.source.WriteString(text)
	}
	s.renderer.Push(text)
	s.flush()
}

// discard removes only the current attempt. Retry notices can follow its
// last delta and must remain in the transcript. Once any part of the reply
// may have reached scrollback, keep it and let the agent mark the restart.
func (s *replyStream) discard() bool {
	t := s.terminal
	t.mu.Lock()
	defer t.mu.Unlock()
	d := &t.display
	if !t.raw || t.viewerOpen || s.interleaved || s.renderer.hasCompletedFence() || t.activeReply != s {
		return false
	}
	if s.chunks > 0 {
		if d.width < 1 || d.height < 2 || s.first+s.chunks > len(d.entries) {
			return false
		}
		frameRows := strings.Count(t.frame, "\n") + 1
		available := d.height - frameRows
		if available < 1 {
			return false
		}
		suffix := viewportText("", d.entries[s.first:], false, d.width, available+1)
		visible := projectViewport(suffix, t.frame != "", d.width, available+2)
		if len(visible.rows) >= available {
			return false
		}
		// Reserve the rows we are erasing. Filling them from older history
		// would duplicate the top of a full viewport in native scrollback.
		remaining := viewportText("", d.entries[s.first+s.chunks:], false, d.width, available+1)
		kept := projectViewport(remaining, t.frame != "", d.width, available+2)
		removed := max(0, len(visible.rows)-len(kept.rows))
		above := t.frameAbove
		painted := t.repaintTranscriptLocked(d.width, d.height, frameRows+removed, func() {
			clear(d.entries[s.first : s.first+s.chunks])
		})
		if painted && t.frame != "" {
			io.WriteString(t.Out, t.frame)
			t.frameAbove = above
		}
	}
	s.renderer = NewMarkdownStream(&s.output, s.renderer.color, s.renderer.palette, s.renderer.width)
	s.source.Reset()
	s.chunks = 0
	t.activeReply = nil
	return true
}

func (s *replyStream) finish() {
	t := s.terminal
	t.mu.Lock()
	defer t.mu.Unlock()
	s.renderer.Finish()
	s.flush()
	t.activeReply = nil
	if s.chunks > 0 && len(t.display.entries) == s.first+s.chunks {
		// Interleaved notices stay in their original positions as literal output.
		var shown strings.Builder
		for _, e := range t.display.entries[s.first:] {
			shown.WriteString(e.shown)
		}
		source := s.source.String()
		color, palette := s.renderer.color, s.renderer.palette
		if t.display.next > s.first {
			var painted strings.Builder
			painted.WriteString(t.display.painted)
			for _, e := range t.display.entries[t.display.next:] {
				painted.WriteString(e.shown)
			}
			t.display.painted = painted.String()
			t.display.next = s.first + 1
		}
		clear(t.display.entries[s.first:])
		t.display.entries = t.display.entries[:s.first]
		t.display.append(shown.String(), func(width int) string {
			var out strings.Builder
			renderer := NewMarkdownStream(&out, color, t.displayPalette(palette), func() int { return width })
			renderer.Push(source)
			renderer.Finish()
			return out.String()
		})
	}
	s.source.Reset()
	s.chunks = 0
	s.interleaved = false
}

func (t *Terminal) replayAssistant(text string) {
	if t.markdownOutput == nil && t.Host == nil {
		t.print("assistant> " + text + "\n")
		return
	}
	t.print("assistant> ")
	s := t.newReplyStream()
	// Feed complete lines to the same parser across batches. Fences, lists,
	// and tables may span a batch boundary.
	const batch = 64 * 1024
	for len(text) > batch {
		end := strings.LastIndexByte(text[:batch], '\n')
		if end < 0 {
			end = strings.IndexByte(text[batch:], '\n')
			if end < 0 {
				break
			}
			end += batch
		}
		s.push(text[:end+1])
		text = text[end+1:]
	}
	s.push(text)
	s.finish()
}

// Called with the terminal lock held. Restore the live parser at the new
// width as well as its output so subsequent deltas continue the same span.
func (s *replyStream) reflow() {
	entries := s.terminal.display.entries
	if s.chunks == 0 || s.interleaved {
		return
	}
	s.renderer = NewMarkdownStream(&s.output, s.renderer.color, s.renderer.palette, s.renderer.width)
	s.renderer.Push(s.source.String())
	entries[s.first] = displayEntry{shown: s.output.String()}
	clear(entries[s.first+1 : s.first+s.chunks])
	s.output.Reset()
}
