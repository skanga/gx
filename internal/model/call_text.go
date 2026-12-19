package model

import (
	"fmt"
	"strings"
	"unicode/utf8"
)

// SafeCallText bounds names at complete escape and UTF-8 boundaries before saving or displaying them.
func SafeCallText(s string, limit int) string {
	return safeText(s, limit, false)
}

// SafeTitleText preserves the joiner in emoji while escaping terminal controls.
func SafeTitleText(s string, limit int) string {
	return safeText(s, limit, true)
}

func safeText(s string, limit int, keepJoiner bool) string {
	var out strings.Builder
	boundary := 0
	for len(s) > 0 {
		r, n := utf8.DecodeRuneInString(s)
		token := s[:n]
		s = s[n:]
		switch {
		case r == utf8.RuneError && n == 1:
			token = fmt.Sprintf("\\x%02x", token[0])
		case keepJoiner && r == 0x200d:
		// Keep the original rune.
		case r < 0x20 || r == 0x7f:
			token = fmt.Sprintf("\\x%02x", r)
		case r >= 0x80 && r <= 0x9f || r >= 0x200b && r <= 0x200f || r >= 0x2028 && r <= 0x202e || r >= 0x2060 && r <= 0x206f || r == 0xfeff:
			token = fmt.Sprintf("\\u{%04x}", r)
		}
		if out.Len()+len(token) > limit {
			return out.String()[:boundary] + "..."
		}
		out.WriteString(token)
		if out.Len() <= limit-3 {
			boundary = out.Len()
		}
	}
	return out.String()
}

// MCPDisplayTitle returns a single-line catalog title within the editor display limit.
func MCPDisplayTitle(title string) string {
	title = strings.Trim(title, " \t\r\n\v\f")
	if strings.IndexFunc(title, func(r rune) bool { return r < 32 || r == 127 }) >= 0 {
		title = ""
	}
	if len(title) > 200 {
		end := 200
		for !utf8.RuneStart(title[end]) {
			end--
		}
		title = title[:end]
	}
	return title
}
