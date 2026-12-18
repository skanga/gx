package terminal

import (
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"gx/internal/model"
)

// Only registered spans expand. Identical text typed by the user stays literal.
type pasteBlock struct {
	start, end, id int
	text           string
	image          *model.Image
}

type draftSnapshot struct {
	bound   []boundSkill
	visible string
	blocks  []pasteBlock
}

func (d draftSnapshot) imageBytes() int {
	n := 0
	for _, b := range d.blocks {
		if b.image != nil {
			n += len(b.image.Base64)
		}
	}
	return n
}

func (c *composer) recall(d draftSnapshot) {
	if d.imageBytes() > 0 {
		fresh := c.freshImageIDs(killedText{text: []rune(d.visible), blocks: d.blocks, bound: d.bound})
		d = draftSnapshot{visible: string(fresh.text), blocks: fresh.blocks, bound: fresh.bound}
	}
	c.restoreDraft(d)
	c.slash.recalled = d.visible
}

func (c *composer) snapshot() draftSnapshot {
	return draftSnapshot{visible: string(c.text), blocks: slices.Clone(c.pastes), bound: slices.Clone(c.bound)}
}

func (c *composer) restoreDraft(d draftSnapshot) {
	c.setDraft(d.visible)
	c.pastes = slices.Clone(d.blocks)
	c.bound = slices.Clone(d.bound)
	for _, b := range c.pastes {
		c.trackBlock(b)
	}
}

func (c *composer) trackBlock(b pasteBlock) {
	if b.image != nil {
		c.lastImageID = max(c.lastImageID, b.id)
	} else {
		c.lastPasteID = max(c.lastPasteID, b.id)
	}
}

func imageBlock(id int, img *model.Image) ([]rune, pasteBlock) {
	label := []rune(fmt.Sprintf("[Image %d]", id))
	return label, pasteBlock{end: len(label), id: id, text: fmt.Sprintf("[Image #%d]", id), image: img}
}

func (c *composer) insertImage(img *model.Image) bool {
	label, block := imageBlock(c.lastImageID+1, img)
	return c.insertAtSelection(label, []pasteBlock{block})
}

func (c *composer) draftImages() []model.Image {
	_, images := c.projectDraft(nil)
	return images
}

var literalImageMarker = regexp.MustCompile(`\[Image #([1-9][0-9]*)\]`)

func (c *composer) expandedDraft() string {
	text, _ := c.projectDraft(nil)
	return text
}

// Restore registered image markers when a fork or retracted steering message
// becomes editable. Older snapshots and explicit attachments have no marker ID.
func (c *composer) restoreMessage(m model.Message) []model.Image {
	c.setDraft(m.Content)
	if len(m.SkillSpans) > 0 {
		defer c.restoreSkillSpans(m)
	}
	if len(m.Images) == 0 {
		return nil
	}
	text := string(c.text)
	markers := literalImageMarker.FindAllStringSubmatchIndex(text, -1)
	counts := make(map[int]int)
	for _, span := range markers {
		id, _ := strconv.Atoi(text[span[2]:span[3]])
		counts[id]++
	}
	bound := make(map[int]*model.Image)
	var pending []model.Image
	for i, img := range m.Images {
		c.lastImageID = max(c.lastImageID, img.ID)
		if img.ID == 0 || counts[img.ID] != 1 {
			pending = append(pending, img)
		} else {
			bound[img.ID] = &m.Images[i]
		}
	}
	if len(bound) == 0 {
		return pending
	}
	c.text = c.text[:0]
	at := 0
	for _, span := range markers {
		id, _ := strconv.Atoi(text[span[2]:span[3]])
		img := bound[id]
		if img == nil {
			continue
		}
		c.text = append(c.text, []rune(text[at:span[0]])...)
		label, b := imageBlock(id, img)
		b.start = len(c.text)
		c.text = append(c.text, label...)
		b.end = len(c.text)
		c.pastes = append(c.pastes, b)
		at = span[1]
	}
	c.text = append(c.text, []rune(text[at:])...)
	c.cursor = len(c.text)
	return pending
}

func (c *composer) projectDraft(visit func(index, byteOffset int)) (string, []model.Image) {
	var images []model.Image
	visitLiteral := func(start, end, offset int) {
		if visit != nil {
			for i := start; i < end; i++ {
				visit(i, offset)
				offset += utf8.RuneLen(c.text[i])
			}
		}
	}
	if len(c.pastes) == 0 {
		visitLiteral(0, len(c.text), 0)
		return string(c.text), nil
	}
	var reserved map[string]bool
	if c.lastImageID > 0 {
		reserved = make(map[string]bool)
		collect := func(s string) {
			for _, m := range literalImageMarker.FindAllStringSubmatch(s, -1) {
				reserved[m[1]] = true
			}
		}
		collect(string(c.text))
		for _, b := range c.pastes {
			if b.image == nil {
				collect(b.text)
			}
		}
	}
	var out strings.Builder
	at, next := 0, c.lastImageID
	for _, b := range c.pastes {
		visitLiteral(at, b.start, out.Len())
		out.WriteString(string(c.text[at:b.start]))
		if b.image != nil {
			img := *b.image
			img.ID = b.id
			if reserved[strconv.Itoa(b.id)] {
				for {
					next++
					if !reserved[strconv.Itoa(next)] {
						break
					}
				}
				img.ID = next
			}
			fmt.Fprintf(&out, "[Image #%d]", img.ID)
			images = append(images, img)
		} else {
			out.WriteString(b.text)
		}
		at = b.end
	}
	visitLiteral(at, len(c.text), out.Len())
	out.WriteString(string(c.text[at:]))
	return out.String(), images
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
		return c.insertAtSelection(chars, nil)
	}
	lines := strings.Count(strings.TrimSuffix(text, "\n"), "\n") + 1
	noun := "lines"
	if lines == 1 {
		noun = "line"
	}
	id := c.lastPasteID + 1
	label := []rune(fmt.Sprintf("[Pasted text #%d, %d %s]", id, lines, noun))
	block := pasteBlock{end: len(label), id: id, text: text}
	return c.insertAtSelection(label, []pasteBlock{block})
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
		c.trackBlock(c.pastes[at+i])
	}
}

// appendRecoveredPrompt claims each saved image marker once. Subsequent literal
// occurrences remain editable text, and attachments without markers go last.
func (c *composer) appendRecoveredPrompt(m model.Message) {
	if c.index < len(c.history) {
		c.restoreDraft(c.draft)
		c.index = len(c.history)
	}
	if len(c.text) > 0 {
		c.text = append(c.text, '\n', '\n')
	}
	var clean composer
	clean.setDraft(m.Content)
	line := string(clean.text)
	used := make([]bool, len(m.Images))
	appendImage := func(i int) {
		used[i] = true
		label, block := imageBlock(c.lastImageID+1, &m.Images[i])
		block.start = len(c.text)
		c.text = append(c.text, label...)
		block.end = len(c.text)
		c.pastes = append(c.pastes, block)
		c.trackBlock(block)
	}
	at := 0
	if len(m.Images) > 0 {
		for _, span := range literalImageMarker.FindAllStringSubmatchIndex(line, -1) {
			id, err := strconv.Atoi(line[span[2]:span[3]])
			if err != nil {
				continue
			}
			for i, img := range m.Images {
				if !used[i] && img.ID == id {
					c.text = append(c.text, []rune(line[at:span[0]])...)
					appendImage(i)
					at = span[1]
					break
				}
			}
		}
	}
	c.text = append(c.text, []rune(line[at:])...)
	for i := range m.Images {
		if !used[i] {
			if len(c.text) > 0 && c.text[len(c.text)-1] != '\n' {
				c.text = append(c.text, ' ')
			}
			appendImage(i)
		}
	}
	c.cursor = len(c.text)
	c.selecting = false
	c.rows = nil
	c.edits = editHistory{}
}
