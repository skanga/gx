package terminal

import (
	"slices"
	"unicode/utf8"
)

type draftEdit struct {
	start, before, after int
	removed, inserted    string
}

type editHistory struct {
	entries        []draftEdit
	applied, bytes int
}

func (h *editHistory) record(e draftEdit) {
	for _, stale := range h.entries[h.applied:] {
		h.bytes -= len(stale.removed) + len(stale.inserted)
	}
	h.entries = slices.Delete(h.entries, h.applied, len(h.entries))
	h.entries = append(h.entries, e)
	h.bytes += len(e.removed) + len(e.inserted)
	for len(h.entries) > 100 || h.bytes > 1<<20 {
		first := h.entries[0]
		h.bytes -= len(first.removed) + len(first.inserted)
		h.entries = slices.Delete(h.entries, 0, 1)
	}
	h.applied = len(h.entries)
}

func (c *composer) replayEdit(redo bool) {
	h := &c.edits
	if redo {
		if h.applied == len(h.entries) {
			return
		}
		e := h.entries[h.applied]
		c.applyEdit(e.start, e.start+utf8.RuneCountInString(e.removed), []rune(e.inserted), e.after)
		h.applied++
	} else {
		if h.applied == 0 {
			return
		}
		e := h.entries[h.applied-1]
		c.applyEdit(e.start, e.start+utf8.RuneCountInString(e.inserted), []rune(e.removed), e.before)
		h.applied--
	}
}

func (c *composer) replaceText(start, end int, inserted []rune, cursor int) {
	if start == end && len(inserted) == 0 {
		return
	}
	e := draftEdit{start: start, before: c.cursor, after: cursor, removed: string(c.text[start:end]), inserted: string(inserted)}
	if c.applyEdit(start, end, inserted, cursor) {
		c.edits = editHistory{}
	} else {
		c.edits.record(e)
	}
}

// A text delta can shift skill locations. Removing a binding makes the edit
// a history boundary because replaying its text would lose the selected path.
func (c *composer) applyEdit(start, end int, inserted []rune, cursor int) (removedBinding bool) {
	delta := len(inserted) - (end - start)
	kept := c.bound[:0]
	for _, b := range c.bound {
		tokenEnd := b.end()
		if end <= b.start {
			b.start += delta
		} else if start < tokenEnd {
			removedBinding = true
			continue
		} else if start == tokenEnd {
			b.ownsSpace = false
		}
		kept = append(kept, b)
	}
	c.bound = kept
	c.text = slices.Replace(c.text, start, end, inserted...)
	c.cursor = cursor
	return removedBinding
}
