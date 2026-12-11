package terminal

import (
	"fmt"
	"io"
	"slices"
	"strings"
)

// The emulator owns scrollback. Keep source entries for the current session
// so the visible window can be projected again when the terminal changes size.
type transcriptDisplay struct {
	entries       []displayEntry
	width, height int
	// Following a repaint the screen contains this suffix, then entries
	// appended since the repaint. Older rows may only exist in scrollback.
	painted string
	next    int
	// Restored history is in native scrollback and is rewrapped by the emulator.
	resumedScrollback bool
}

type displayEntry struct {
	shown  string
	render func(width int) string
}

func (d *transcriptDisplay) append(shown string, render func(int) string) {
	if shown != "" {
		d.entries = append(d.entries, displayEntry{shown, render})
	}
}

func (d *transcriptDisplay) reset() {
	*d = transcriptDisplay{width: d.width, height: d.height}
}

// Render backwards only far enough to cover the viewport. Entries can split
// a single line, for example the role label preceding a restored reply.
func viewportText(prefix string, entries []displayEntry, layout bool, width, limit int) string {
	var parts []string
	lines := 0
	for i := len(entries) - 1; i >= -1 && lines <= limit; i-- {
		text := prefix
		if i >= 0 {
			e := entries[i]
			text = e.shown
			if layout && e.render != nil {
				text = e.render(width)
			}
		}
		if text == "" {
			continue
		}
		parts = append(parts, text)
		lines += strings.Count(text, "\n")
	}
	slices.Reverse(parts)
	return strings.Join(parts, "")
}

type viewport struct {
	rows    []string
	pending string
	open    bool
}

func projectViewport(body string, hasFrame bool, width, height int) viewport {
	var v viewport
	if hasFrame {
		cut := strings.LastIndexByte(body, '\n') + 1
		v.pending, body = body[cut:], body[:cut]
	}
	if body == "" {
		return v
	}
	v.open = !strings.HasSuffix(body, "\n")
	limit := height - 1
	if v.open {
		limit = height
	}
	logical := strings.Split(strings.TrimSuffix(body, "\n"), "\n")
	var rows []string
	for _, line := range logical[max(0, len(logical)-limit):] {
		b := blockWriter{width: width}
		b.writeCells(line)
		rows = append(rows, strings.Split(b.out.String(), "\n")...)
	}
	v.rows = rows[max(0, len(rows)-limit):]
	return v
}

func (t *Terminal) resizeTranscriptLocked(width, height, nextFrameRows int) {
	if !t.raw || width < 1 || height < 2 || width == t.display.width && height == t.display.height {
		return
	}
	t.frameTrace.Line("resize", "viewport previous_cols=%d previous_rows=%d cols=%d rows=%d", t.display.width, t.display.height, width, height)
	t.counters.resizes.Add(1)
	t.repaintTranscriptLocked(width, height, nextFrameRows, nil)
}

// Restore the session's scrollback and footer together after the terminal has
// finished resizing. Alternate screens retain ownership until they close.
func (t *Terminal) settleResize(width, height int, resetPrefix string) (bool, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.viewerOpen {
		return false, nil
	}
	if t.instance != nil {
		t.instance.host.mu.Lock()
		visible := t.instance.host.active == t.instance && !t.instance.host.menu
		t.instance.host.mu.Unlock()
		if !visible {
			return false, nil
		}
	}
	d := &t.display
	if width < 1 || height < 2 || d.width != width || d.height != height {
		return false, nil
	}
	if err := t.resumeWrites.finishForResize(); err != nil {
		return false, err
	}
	var body strings.Builder
	for _, entry := range d.entries {
		if entry.render != nil {
			body.WriteString(entry.render(width))
		} else {
			body.WriteString(entry.shown)
		}
	}
	text := body.String()
	visible := text
	if t.frame != "" {
		cut := strings.LastIndexByte(text, '\n') + 1
		t.tail.Reset()
		t.tail.WriteString(text[cut:])
		visible = text[:cut]
	}
	var frame strings.Builder
	frame.WriteString(resetPrefix)
	sync := syncUpdatesEnabled()
	if sync {
		frame.WriteString("\x1b[?2026h")
	}
	frame.WriteString("\x1b[?25l\x1b[0m\x1b[2J\x1b[3J\x1b[H")
	frame.WriteString(strings.ReplaceAll(visible, "\n", "\r\n"))
	frame.WriteString(t.frame)
	if t.progress.painted != "" {
		frame.WriteString(progressPaint(t.progress.painted))
	}
	if sync {
		frame.WriteString("\x1b[?2026l")
	}
	frame.WriteString("\x1b[?25h")
	var n int
	var err error
	if t.instance == nil {
		n, err = io.WriteString(t.Out, frame.String())
	} else {
		var shown bool
		n, shown, err = t.instance.writeForeground([]byte(frame.String()), t.clearTmuxHistory)
		if !shown {
			return false, nil
		}
	}
	t.frameTrace.Line("frame_commit", "wire_frame bytes=%d accepted_bytes=%d complete=%t", frame.Len(), n, n == frame.Len() && err == nil)
	if err == nil && n != frame.Len() {
		err = io.ErrShortWrite
	}
	if err != nil {
		return false, err
	}
	d.next = len(d.entries)
	// Only the viewport suffix is needed by the next incremental repaint.
	suffix := text
	for end, rows := len(text), 0; end > 0; rows++ {
		i := strings.LastIndexByte(text[:end], '\n')
		if i < 0 {
			break
		}
		if rows == height {
			suffix = text[i+1:]
			break
		}
		end = i
	}
	d.painted = strings.Clone(suffix)
	t.lineOpen = t.frame == "" && visible != "" && !strings.HasSuffix(visible, "\n")
	t.counters.redraws.Add(1)
	t.frameTrace.Line("resize", "settled_reset_committed")
	return true, nil
}

// Project from the rows currently on screen to the updated source entries.
func (t *Terminal) repaintTranscriptLocked(width, height, nextFrameRows int, replace func()) bool {
	d := &t.display
	t.clearProgressLocked()
	// For a resumed transcript the emulator has already rewrapped scrollback
	// at the new width. Measuring at the old width can rewind to a different
	// logical line and append a second copy of the transcript suffix.
	paintedWidth := d.width
	if paintedWidth < 1 || d.resumedScrollback {
		paintedWidth = width
	}
	d.width, d.height = width, height
	hadFrame := t.frame != ""
	original := viewportText(d.painted, d.entries[d.next:], false, width, height)
	before := projectViewport(original, hadFrame, paintedWidth, max(1, height-strings.Count(t.frame, "\n")))
	if replace != nil {
		replace()
	} else if t.activeReply != nil {
		t.activeReply.reflow()
	}
	body := viewportText("", d.entries, true, width, height)
	after := projectViewport(body, hadFrame, width, max(1, height-nextFrameRows+1))
	d.next = len(d.entries)
	t.tail.Reset()
	t.tail.WriteString(after.pending)
	if slices.Equal(before.rows, after.rows) && before.open == after.open {
		d.painted = strings.TrimSuffix(original, before.pending) + after.pending
		return false
	}
	t.counters.redraws.Add(1)
	t.eraseFrame()
	t.frameAbove = 0
	up := len(before.rows)
	if before.open {
		up--
	}
	// Updating a group at the current width leaves earlier identical rows in place.
	first := 0
	if replace != nil {
		for first < up && first < len(after.rows) && before.rows[first] == after.rows[first] {
			first++
		}
		up -= first
	}
	if up > 0 {
		fmt.Fprintf(t.Out, "\x1b[%dA", up)
	}
	fmt.Fprint(t.Out, "\r\x1b[J")
	visible := strings.Join(after.rows, "\n")
	if len(after.rows) > 0 && !after.open {
		visible += "\n"
	}
	suffix := strings.Join(after.rows[first:], "\r\n")
	if first < len(after.rows) && !after.open {
		suffix += "\r\n"
	}
	fmt.Fprint(t.Out, suffix)
	t.lineOpen = after.open
	d.painted = visible + after.pending
	return true
}
