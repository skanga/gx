package terminal

import (
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/rivo/uniseg"

	"gx/internal/mcp"
	"gx/internal/workspace"
)

type key int32

const (
	left key = 0x110000 + iota
	right
	up
	down
	home
	end
	del
	wordLeft
	wordRight
	deleteWordLeft
	deleteWordRight
)

type boundSkill struct {
	start     int
	skill     workspace.Skill
	ownsSpace bool
}

func (b boundSkill) end() int { return b.start + 1 + utf8.RuneCountInString(b.skill.Name) }

type killedText struct {
	text  []rune
	bound []boundSkill
}

type composer struct {
	killed           killedText
	slash            slashMenu
	loadServers      func() []mcp.Server
	bound            []boundSkill
	inline           *inlineSkills
	files            *filePicker
	workspaceActions []string
	workspaceAction  int
	text             []rune
	cursor           int
	autoSpaceCursor  int
	history          []string
	index            int
	draft            string
}

func (c *composer) set(text string) {
	c.slash = slashMenu{}
	c.autoSpaceCursor = 0
	c.bound = nil
	c.inline = nil
	c.files = nil
	c.workspaceActions = nil
	c.workspaceAction = 0
	c.text = []rune(strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, text))
	c.cursor = len(c.text)
}

func (c *composer) clear() {
	c.set("")
	c.index = len(c.history)
	c.draft = ""
}

func (c *composer) remember(line string) {
	if line != "" && (len(c.history) == 0 || line != c.history[len(c.history)-1]) {
		c.history = append(c.history, line)
		if len(c.history) > 100 {
			c.history = c.history[len(c.history)-100:]
		}
	}
	c.clear()
}

func (c *composer) edit(k key) {
	if c.autoSpaceCursor != 0 {
		claim := k == ' ' && c.cursor == c.autoSpaceCursor && c.text[c.cursor-1] == ' '
		c.autoSpaceCursor = 0
		if claim {
			for i := range c.bound {
				if c.bound[i].end() == c.cursor-1 {
					c.bound[i].ownsSpace = false
				}
			}
			return
		}
	}
	oldLen, oldCursor := len(c.text), c.cursor
	switch k {
	case wordLeft, wordRight:
		c.cursor = c.wordBoundary(k)
	case deleteWordLeft, deleteWordRight, 8, 127, del, 4:
		start, end := c.editRange(k)
		c.text = append(c.text[:start], c.text[end:]...)
		c.cursor = start
	case left, 2:
		c.cursor, _ = c.editRange(left)
	case right, 6:
		_, c.cursor = c.editRange(right)
	case home, 1:
		c.cursor = 0
	case end, 5:
		c.cursor = len(c.text)
	case 21, 11, 23:
		start, end := c.cursor, c.cursor
		switch k {
		case 21:
			start = 0
		case 11:
			end = len(c.text)
		case 23:
			start = c.whitespaceWordStart()
		}
		if start < end {
			c.captureKill(start, end)
			c.text = slices.Delete(c.text, start, end)
			c.cursor = start
		}
	case 25:
		c.text = slices.Insert(c.text, c.cursor, c.killed.text...)
		c.cursor += len(c.killed.text)
	case up, 16:
		if c.index > 0 {
			if c.index == len(c.history) {
				c.draft = string(c.text)
			}
			c.index--
			c.set(c.history[c.index])
		}
	case down, 14:
		if c.index < len(c.history) {
			c.index++
			if c.index == len(c.history) {
				c.set(c.draft)
			} else {
				c.set(c.history[c.index])
			}
		}
	default:
		r := rune(k)
		if k == '\t' {
			r = ' '
		}
		if k >= 0 && k <= unicode.MaxRune && !unicode.IsControl(r) {
			c.text = append(c.text, 0)
			copy(c.text[c.cursor+1:], c.text[c.cursor:])
			c.text[c.cursor] = r
			c.cursor++
		}
	}
	delta := len(c.text) - oldLen
	if delta != 0 && len(c.bound) > 0 {
		pos := min(oldCursor, c.cursor)
		if delta > 0 {
			pos = oldCursor
		}
		end := pos - min(delta, 0)
		kept := c.bound[:0]
		for _, binding := range c.bound {
			tokenEnd := binding.end()
			if (delta > 0 && pos == tokenEnd) || (delta < 0 && pos <= tokenEnd && tokenEnd < end) {
				binding.ownsSpace = false
			}
			if end <= binding.start {
				binding.start += delta
			} else if pos < tokenEnd {
				continue
			}
			kept = append(kept, binding)
		}
		c.bound = kept
	}
	if k == 25 && len(c.killed.bound) != 0 {
		at := len(c.bound)
		for i, b := range c.bound {
			if b.start >= oldCursor {
				at = i
				break
			}
		}
		c.bound = slices.Insert(c.bound, at, c.killed.bound...)
		for i := range c.killed.bound {
			c.bound[at+i].start += oldCursor
		}
	}
}

func (c *composer) captureKill(start, end int) {
	kill := killedText{text: slices.Clone(c.text[start:end])}
	for _, b := range c.bound {
		if b.start >= start && b.end() <= end {
			b.ownsSpace = b.ownsSpace && b.end() < end && c.text[b.end()] == ' '
			b.start -= start
			kill.bound = append(kill.bound, b)
		}
	}
	c.killed = kill
}

func (c *composer) whitespaceWordStart() int {
	start := c.cursor
	for start > 0 && c.text[start-1] == ' ' {
		start--
	}
	wordEnd := start
	for start > 0 && c.text[start-1] != ' ' {
		start--
	}
	// A bound skill may contain spaces, or touch ordinary text on its left.
	// The first skill encountered while moving left ends the cut.
	for i := len(c.bound) - 1; i >= 0; i-- {
		b := c.bound[i]
		if end := b.end(); end >= start && end <= wordEnd {
			return b.start
		}
	}
	return start
}

func wordCharacter(r rune) bool {
	return r >= 0xc0 || r == '_' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9'
}

// editRange returns the character, word, or bound skill touched by this key.
func (c *composer) editRange(k key) (int, int) {
	backward := k == left || k == deleteWordLeft || k == 8 || k == 127
	stop := len(c.text)
	for _, b := range c.bound {
		end := b.end()
		if backward && b.start < c.cursor && c.cursor <= end {
			return b.start, end
		}
		if !backward && b.start <= c.cursor && c.cursor < end {
			if k != right && c.cursor == b.start && b.ownsSpace && end < len(c.text) && c.text[end] == ' ' {
				end++
			}
			return b.start, end
		}
		if b.start > c.cursor {
			stop = min(stop, b.start)
		}
	}
	if k == left || k == 8 || k == 127 {
		if c.cursor > 1 && c.text[c.cursor-1] < utf8.RuneSelf && c.text[c.cursor-2] < utf8.RuneSelf {
			return c.cursor - 1, c.cursor
		}
		start, end := 0, 0
		clusters := uniseg.NewGraphemes(string(c.text[:c.cursor]))
		for clusters.Next() {
			start = end
			end += utf8.RuneCountInString(clusters.Str())
		}
		return start, c.cursor
	}
	if k == right || k == del || k == 4 {
		if c.cursor+1 < stop && c.text[c.cursor] < utf8.RuneSelf && c.text[c.cursor+1] < utf8.RuneSelf {
			return c.cursor, c.cursor + 1
		}
		clusters := uniseg.NewGraphemes(string(c.text[c.cursor:stop]))
		if clusters.Next() {
			return c.cursor, c.cursor + utf8.RuneCountInString(clusters.Str())
		}
		return c.cursor, c.cursor
	}
	if k == deleteWordLeft {
		return c.wordBoundary(wordLeft), c.cursor
	}
	end := c.cursor
	for end < stop && wordCharacter(c.text[end]) {
		end++
	}
	for end < stop && !wordCharacter(c.text[end]) {
		end++
	}
	return c.cursor, end
}

// Word motion uses fx's character classes and treats a bound skill as one
// editable token. Cursor and binding offsets are measured in runes.
func (c *composer) wordBoundary(direction key) int {
	start, stop := 0, c.cursor
	fallback := 0
	if direction == wordRight {
		start, stop, fallback = c.cursor, len(c.text), len(c.text)
	}
	for _, binding := range c.bound {
		end := binding.end()
		if direction == wordLeft && end <= c.cursor && end > start {
			start, fallback = end, binding.start
		}
		if direction == wordRight && binding.start >= c.cursor && binding.start < stop {
			stop, fallback = binding.start, end
		}
	}
	inWord := false
	offset := start
	clusters := uniseg.NewGraphemes(string(c.text[start:stop]))
	for clusters.Next() {
		r := c.text[offset]
		word := wordCharacter(r)
		if direction == wordRight && inWord && !word {
			return offset
		}
		if direction == wordLeft && word && !inWord && offset != start {
			fallback = offset
		}
		offset += utf8.RuneCountInString(clusters.Str())
		inWord = word
	}
	if direction == wordRight && inWord {
		return stop
	}
	return fallback
}

// Keep the cursor visible without wrapping into scrollback. Measure visible
// text in terminal cells, including wide characters and combining marks.
func (c *composer) viewport(width int) (text string, back int) {
	start, stop := c.cursor, c.cursor
	cells := 0
	leftWidth := width
	if stop < len(c.text) {
		leftWidth = max(0, width-uniseg.StringWidth(string(c.text[stop])))
	}
	for start > 0 {
		n := uniseg.StringWidth(string(c.text[start-1]))
		if cells+n > leftWidth {
			break
		}
		cells += n
		start--
	}
	for stop < len(c.text) {
		n := uniseg.StringWidth(string(c.text[stop]))
		if cells+n > width {
			break
		}
		cells += n
		stop++
	}
	return string(c.text[start:stop]), uniseg.StringWidth(string(c.text[c.cursor:stop]))
}

func clean(s string) string {
	return strings.Map(func(r rune) rune {
		if r != '\n' && r != '\t' && unicode.IsControl(r) {
			return '�'
		}
		return r
	}, s)
}
