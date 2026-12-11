package terminal

import (
	"fmt"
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
