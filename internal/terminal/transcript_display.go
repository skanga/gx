package terminal

import (
	"fmt"
	"slices"
	"strings"

	"github.com/charmbracelet/x/term"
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
func viewportRows(prefix string, entries []displayEntry, layout bool, width, limit int) []string {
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
	body := strings.Join(parts, "")
	if body == "" {
		return nil
	}
	logical := strings.Split(strings.TrimSuffix(body, "\n"), "\n")
	var rows []string
	for _, line := range logical[max(0, len(logical)-limit):] {
		b := blockWriter{width: width}
		b.writeCells(line)
		rows = append(rows, strings.Split(b.out.String(), "\n")...)
	}
	return rows[max(0, len(rows)-limit):]
}

func (t *Terminal) resizeTranscript() {
	t.mu.Lock()
	defer t.mu.Unlock()
	if !t.raw {
		return
	}
	d := &t.display
	width, height, err := term.GetSize(t.fd)
	if err != nil || width < 1 || height < 2 || (width == d.width && height == d.height) {
		return
	}
	d.width, d.height = width, height
	before := viewportRows(d.painted, d.entries[d.next:], false, width, height-1)
	after := viewportRows("", d.entries, true, width, height-1)
	if slices.Equal(before, after) {
		return
	}
	t.eraseFrame()
	t.frameAbove = 0
	t.frame = ""
	if len(before) > 0 {
		fmt.Fprintf(t.Out, "\x1b[%dA", len(before))
	}
	fmt.Fprint(t.Out, "\r\x1b[J")
	d.painted = ""
	if len(after) > 0 {
		d.painted = strings.Join(after, "\n") + "\n"
		fmt.Fprint(t.Out, strings.ReplaceAll(d.painted, "\n", "\r\n"))
	}
	d.next = len(d.entries)
}
