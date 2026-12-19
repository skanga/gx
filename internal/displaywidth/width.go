// Package displaywidth measures terminal text using the display units in fx.
package displaywidth

import (
	"sort"
	"unicode/utf8"
)

type interval struct{ first, last rune }

func includes(table []interval, r rune) bool {
	i := sort.Search(len(table), func(i int) bool { return table[i].last >= r })
	return i < len(table) && table[i].first <= r
}

type emojiNode struct {
	first, count uint16
	terminal     bool
}
type emojiEdge struct {
	char rune
	next uint16
}

// Longest standardized emoji sequence at the start of s. Several valid
// sequences can share a prefix, including flags, skin tones and ZWJ families.
func emojiPrefix(s string) int {
	node := emojiNodes[emojiRoot]
	longest := 0
	for i, r := range s {
		edges := emojiEdges[node.first : node.first+node.count]
		k := sort.Search(len(edges), func(k int) bool { return edges[k].char >= r })
		if k == len(edges) || edges[k].char != r {
			break
		}
		node = emojiNodes[edges[k].next]
		if node.terminal {
			longest = i + utf8.RuneLen(r)
		}
		if node.count == 0 {
			break
		}
	}
	return longest
}

func zeroWidth(r rune) bool {
	switch {
	case r < 32, r >= 0x7f && r <= 0x9f, r == 0xfeff,
		r >= 0x0300 && r <= 0x036f, r >= 0x1ab0 && r <= 0x1aff, r >= 0x1dc0 && r <= 0x1dff,
		r >= 0x20d0 && r <= 0x20ff, r >= 0xfe20 && r <= 0xfe2f, r >= 0xfe00 && r <= 0xfe0f,
		r >= 0x200b && r <= 0x200f, r >= 0x202a && r <= 0x202e, r >= 0x2060 && r <= 0x206f,
		r >= 0xe0001 && r <= 0xe007f, r >= 0xe0100 && r <= 0xe01ef:
		return true
	}
	return includes(emojiModifiers, r)
}

func unit(s string) (bytes, cells int) {
	r, n := utf8.DecodeRuneInString(s)
	if r < utf8.RuneSelf {
		if r < 32 || r == 127 {
			return n, 0
		}
		// ASCII can only start an emoji when followed by a keycap or selector.
		if n == len(s) || s[n] < utf8.RuneSelf || !(r == '#' || r == '*' || (r >= '0' && r <= '9')) {
			return n, 1
		}
		next, k := utf8.DecodeRuneInString(s[n:])
		if next == 0xfe0f {
			next, _ = utf8.DecodeRuneInString(s[n+k:])
		}
		if next != 0x20e3 {
			return n, 1
		}
	}
	if k := emojiPrefix(s); k != 0 {
		return k, 2
	}
	if n < len(s) && s[n] >= utf8.RuneSelf {
		selector, k := utf8.DecodeRuneInString(s[n:])
		if (selector == 0xfe0e || selector == 0xfe0f) && includes(variationBases, r) {
			if selector == 0xfe0f || includes(wide, r) {
				return n + k, 2
			}
			return n + k, 1
		}
	}
	if zeroWidth(r) {
		return n, 0
	}
	if includes(wide, r) || includes(emojiPresentation, r) {
		return n, 2
	}
	return n, 1
}

func Width(s string) int {
	width := 0
	for len(s) > 0 {
		n, w := unit(s)
		width += w
		s = s[n:]
	}
	return width
}

// Prefix returns complete display units that fit within the requested width.
func Prefix(s string, cells int) string {
	if cells <= 0 {
		return ""
	}
	i := 0
	for i < len(s) {
		n, w := unit(s[i:])
		if w > cells {
			break
		}
		cells -= w
		i += n
	}
	return s[:i]
}

// WrappedLines counts physical terminal rows after a line reflows to columns.
func WrappedLines(s string, columns int) int {
	lines, used := 1, 0
	for len(s) > 0 {
		n, cells := unit(s)
		if cells > 0 && used > 0 && used+cells > columns {
			lines++
			used = 0
		}
		used += cells
		s = s[n:]
	}
	return lines
}
