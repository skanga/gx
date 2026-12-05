package terminal

import (
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"
)

// Only registered spans expand. Identical text typed by the user stays literal.
type pasteBlock struct {
	start, end, id int
	text           string
}

type draftSnapshot struct {
	visible string
	blocks  []pasteBlock
}

func (c *composer) snapshot() draftSnapshot {
	return draftSnapshot{string(c.text), slices.Clone(c.pastes)}
}

func (c *composer) restoreDraft(d draftSnapshot) {
	c.setDraft(d.visible)
	c.pastes = slices.Clone(d.blocks)
	for _, b := range c.pastes {
		c.lastPasteID = max(c.lastPasteID, b.id)
	}
}

func (c *composer) expandedDraft() string {
	if len(c.pastes) == 0 {
		return string(c.text)
	}
	var out strings.Builder
	at := 0
	for _, b := range c.pastes {
		out.WriteString(string(c.text[at:b.start]))
		out.WriteString(b.text)
		at = b.end
	}
	out.WriteString(string(c.text[at:]))
	return out.String()
}

// Use the maximum UTF-8 width to avoid scanning the draft on ordinary keystrokes.
func (c *composer) fitsEdit(start, end int, inserted []rune, blocks []pasteBlock) bool {
	extra := 0
	for _, b := range c.pastes {
		if b.end <= start || b.start >= end {
			extra += len(b.text) - (b.end - b.start)
		}
	}
	for _, b := range blocks {
		extra += len(b.text) - (b.end - b.start)
	}
	if extra+utf8.UTFMax*(len(c.text)-(end-start)+len(inserted)) <= pasteLimit {
		return true
	}
	return extra+len(string(c.text[:start]))+len(string(c.text[end:]))+len(string(inserted)) <= pasteLimit
}

func (c *composer) insertPaste(text string, compact bool) bool {
	if !compact || utf8.RuneCountInString(text) <= 1000 {
		chars := []rune(text)
		return c.replaceWithPastes(c.cursor, c.cursor, chars, c.cursor+len(chars), nil)
	}
	lines := strings.Count(strings.TrimSuffix(text, "\n"), "\n") + 1
	noun := "lines"
	if lines == 1 {
		noun = "line"
	}
	id := c.lastPasteID + 1
	label := []rune(fmt.Sprintf("[Pasted text #%d, %d %s]", id, lines, noun))
	block := pasteBlock{end: len(label), id: id, text: text}
	return c.replaceWithPastes(c.cursor, c.cursor, label, c.cursor+len(label), []pasteBlock{block})
}

// Paste spans in cut buffers and edit records are relative to the replaced text.
func (c *composer) blocksIn(start, end int) []pasteBlock {
	var found []pasteBlock
	for _, b := range c.pastes {
		if start <= b.start && b.end <= end {
			b.start -= start
			b.end -= start
			found = append(found, b)
		}
	}
	return found
}

func (c *composer) shiftBlocks(start, end, delta int, inserted []pasteBlock) {
	at := 0
	kept := c.pastes[:0]
	for _, b := range c.pastes {
		switch {
		case b.end <= start:
			at++
		case b.start >= end:
			b.start += delta
			b.end += delta
		default:
			continue
		}
		kept = append(kept, b)
	}
	clear(c.pastes[len(kept):])
	c.pastes = slices.Insert(kept, at, inserted...)
	for i := range inserted {
		c.pastes[at+i].start += start
		c.pastes[at+i].end += start
		c.lastPasteID = max(c.lastPasteID, c.pastes[at+i].id)
	}
}
