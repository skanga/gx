package profile

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
	"unicode/utf8"
)

var errHookMatcher = errors.New("invalid hook matcher")

// fx matches bytes. Give RE2 one rune per byte so dots, classes and repeats
// keep the same meaning on both ASCII names and UTF-8 text.
func hookMatcherText(value string) string {
	for i := 0; i < len(value); i++ {
		if value[i] < utf8.RuneSelf {
			continue
		}
		var text strings.Builder
		text.Grow(len(value))
		text.WriteString(value[:i])
		for ; i < len(value); i++ {
			text.WriteRune(rune(value[i]))
		}
		return text.String()
	}
	return value
}

type matcherScanner struct {
	text string
	pos  int
}
type matcherClass [256]bool

// An item is either one literal byte or a shorthand character class.
type matcherItem struct {
	literal   byte
	shorthand byte
}

func (s *matcherScanner) item() (matcherItem, error) {
	c := s.text[s.pos]
	s.pos++
	if c != '\\' {
		return matcherItem{literal: c}, nil
	}
	if s.pos == len(s.text) {
		return matcherItem{}, errHookMatcher
	}
	c = s.text[s.pos]
	s.pos++
	switch c {
	case 'd', 'D', 's', 'S', 'w', 'W':
		return matcherItem{shorthand: c}, nil
	}
	if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' {
		return matcherItem{}, errHookMatcher
	}
	return matcherItem{literal: c}, nil
}

func (c *matcherClass) add(item matcherItem) {
	if item.shorthand == 0 {
		c[item.literal] = true
		return
	}
	for i := range c {
		digit := i >= '0' && i <= '9'
		word := digit || i >= 'A' && i <= 'Z' || i >= 'a' && i <= 'z' || i == '_'
		space := i == ' ' || i >= '\t' && i <= '\r'
		var matches bool
		switch item.shorthand {
		case 'd', 'D':
			matches = digit
		case 'w', 'W':
			matches = word
		case 's', 'S':
			matches = space
		}
		if item.shorthand <= 'Z' {
			matches = !matches
		}
		if matches {
			c[i] = true
		}
	}
}

func (c *matcherClass) write(out *strings.Builder) {
	var ranges strings.Builder
	for i := 0; i < len(c); i++ {
		if !c[i] {
			continue
		}
		start := i
		for i+1 < len(c) && c[i+1] {
			i++
		}
		fmt.Fprintf(&ranges, `\x{%x}`, start)
		if start != i {
			fmt.Fprintf(&ranges, `-\x{%x}`, i)
		}
	}
	if ranges.Len() == 0 {
		out.WriteString(`[^\x00-\x{ff}]`)
		return
	}
	out.WriteByte('[')
	out.WriteString(ranges.String())
	out.WriteByte(']')
}

func (s *matcherScanner) class(out *strings.Builder) error {
	var set matcherClass
	s.pos++ // '['
	negate := s.pos < len(s.text) && s.text[s.pos] == '^'
	if negate {
		s.pos++
	}
	for first := true; s.pos < len(s.text); first = false {
		if !first && s.text[s.pos] == ']' {
			s.pos++
			if negate {
				for i := range set {
					set[i] = !set[i]
				}
			}
			set.write(out)
			return nil
		}
		low, err := s.item()
		if err != nil {
			return err
		}
		if low.shorthand != 0 || s.pos+1 >= len(s.text) || s.text[s.pos] != '-' || s.text[s.pos+1] == ']' {
			set.add(low)
			continue
		}
		s.pos++
		high, err := s.item()
		if err != nil || high.shorthand != 0 || high.literal < low.literal {
			return errHookMatcher
		}
		for i := int(low.literal); i <= int(high.literal); i++ {
			set[i] = true
		}
	}
	return errHookMatcher
}

// Translate fx's bounded matcher grammar before compiling with Go's regexp
// engine. In particular, repetition counts and inline flags have no fx meaning.
func compileHookPattern(text string) (*regexp.Regexp, error) {
	if len(text) > 1024 {
		return nil, errors.New("matcher is longer than 1024 bytes")
	}
	if text == "" || text == "*" {
		return nil, nil
	}
	if hookNames.MatchString(text) {
		if strings.Trim(text, "|") == "" {
			return nil, errHookMatcher
		}
		return nil, nil
	}
	var out strings.Builder
	out.WriteString("(?s)")
	s := matcherScanner{text: text}
	depth := 0
	for s.pos < len(text) {
		c := text[s.pos]
		switch c {
		case '{', '}':
			return nil, errHookMatcher
		case '(':
			s.pos++
			depth++
			if depth > 32 {
				return nil, errHookMatcher
			}
			if s.pos < len(text) && text[s.pos] == '?' {
				if !strings.HasPrefix(text[s.pos:], "?:") {
					return nil, errHookMatcher
				}
				s.pos += 2
			}
			out.WriteString("(?:")
		case ')':
			s.pos++
			depth--
			if depth < 0 {
				return nil, errHookMatcher
			}
			out.WriteByte(c)
		case '[':
			if err := s.class(&out); err != nil {
				return nil, err
			}
		case '.', '^', '$', '*', '+', '?', '|':
			s.pos++
			out.WriteByte(c)
		default:
			item, err := s.item()
			if err != nil {
				return nil, err
			}
			if item.shorthand != 0 {
				var set matcherClass
				set.add(item)
				set.write(&out)
			} else {
				out.WriteString(regexp.QuoteMeta(string(rune(item.literal))))
			}
		}
	}
	if depth != 0 {
		return nil, errHookMatcher
	}
	return regexp.Compile(out.String())
}
