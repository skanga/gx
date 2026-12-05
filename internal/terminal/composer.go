package terminal

import (
	"strings"
	"unicode"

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
)

type boundSkill struct {
	start int
	skill workspace.Skill
}

type composer struct {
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
			return
		}
	}
	oldLen, oldCursor := len(c.text), c.cursor
	switch k {
	case left, 2:
		c.cursor = max(0, c.cursor-1)
	case right, 6:
		c.cursor = min(len(c.text), c.cursor+1)
	case home, 1:
		c.cursor = 0
	case end, 5:
		c.cursor = len(c.text)
	case 8, 127:
		if c.cursor > 0 {
			c.cursor--
			c.text = append(c.text[:c.cursor], c.text[c.cursor+1:]...)
		}
	case del, 4:
		if c.cursor < len(c.text) {
			c.text = append(c.text[:c.cursor], c.text[c.cursor+1:]...)
		}
	case 21:
		c.text = append(c.text[:0], c.text[c.cursor:]...)
		c.cursor = 0
	case 11:
		c.text = c.text[:c.cursor]
	case 23:
		start := c.cursor
		for start > 0 && unicode.IsSpace(c.text[start-1]) {
			start--
		}
		for start > 0 && !unicode.IsSpace(c.text[start-1]) {
			start--
		}
		c.text = append(c.text[:start], c.text[c.cursor:]...)
		c.cursor = start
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
			if end <= binding.start {
				binding.start += delta
			} else if pos < binding.start+1+len([]rune(binding.skill.Name)) {
				continue
			}
			kept = append(kept, binding)
		}
		c.bound = kept
	}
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
