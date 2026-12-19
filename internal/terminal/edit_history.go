package terminal

import (
	"slices"
	"unicode/utf8"
)

type draftEdit struct {
	start, before, after          int
	removed, inserted             string
	removedBlocks, insertedBlocks []pasteBlock
}

func (e draftEdit) backingBytes() int {
	n := 0
	for _, block := range e.removedBlocks {
		n += len(block.text)
		if block.image != nil {
			n += len(block.image.Base64)
		}
	}
	for _, block := range e.insertedBlocks {
		n += len(block.text)
		if block.image != nil {
			n += len(block.image.Base64)
		}
	}
	return n
}

type editHistory struct {
	entries                 []draftEdit
	applied, bytes, backing int
}

func (h *editHistory) record(e draftEdit) {
	for _, stale := range h.entries[h.applied:] {
		h.bytes -= len(stale.removed) + len(stale.inserted)
		h.backing -= stale.backingBytes()
	}
	h.entries = slices.Delete(h.entries, h.applied, len(h.entries))
	h.entries = append(h.entries, e)
	h.bytes += len(e.removed) + len(e.inserted)
	h.backing += e.backingBytes()
	for len(h.entries) > 100 || h.bytes > 1<<20 || h.backing > 2*pasteLimit {
		first := h.entries[0]
		h.bytes -= len(first.removed) + len(first.inserted)
		h.backing -= first.backingBytes()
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
		c.applyEdit(e.start, e.start+utf8.RuneCountInString(e.removed), []rune(e.inserted), e.after, e.insertedBlocks)
		h.applied++
	} else {
		if h.applied == 0 {
			return
		}
		e := h.entries[h.applied-1]
		c.applyEdit(e.start, e.start+utf8.RuneCountInString(e.inserted), []rune(e.removed), e.before, e.removedBlocks)
		h.applied--
	}
}

func (c *composer) replaceText(start, end int, inserted []rune, cursor int) {
	c.replaceWithPastes(start, end, inserted, cursor, nil)
}

func (c *composer) replaceWithPastes(start, end int, inserted []rune, cursor int, blocks []pasteBlock) bool {
	if start == end && len(inserted) == 0 {
		return true
	}
	if !c.fitsEdit(start, end, inserted, blocks) {
		c.limitRejected = true
		return false
	}
	e := draftEdit{start: start, before: c.cursor, after: cursor, removed: string(c.text[start:end]), inserted: string(inserted), removedBlocks: c.blocksIn(start, end), insertedBlocks: blocks}
	if c.applyEdit(start, end, inserted, cursor, blocks) {
		c.edits = editHistory{}
	} else {
		c.edits.record(e)
	}
	return true
}

// A text delta can shift skill locations. Removing a binding makes the edit
// a history boundary because replaying its text would lose the selected path.
func (c *composer) applyEdit(start, end int, inserted []rune, cursor int, blocks []pasteBlock) (removedBinding bool) {
	c.selecting = false
	c.movingVertically = false
	c.rows = nil
	delta := len(inserted) - (end - start)
	c.shiftBlocks(start, end, delta, blocks)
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
