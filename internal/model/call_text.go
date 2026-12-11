package model

import (
	"fmt"
	"strings"
	"unicode/utf8"
)

// SafeCallText bounds names at complete escape and UTF-8 boundaries before saving or displaying them.
func SafeCallText(s string, limit int) string {
	var out strings.Builder
	boundary := 0
	for _, r := range s {
		token := string(r)
		switch {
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
