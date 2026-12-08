package model

import (
	"fmt"
	"regexp"
	"strings"
)

// ContextScalar escapes text for a single field in model context and notices.
func ContextScalar(s string) string {
	var b strings.Builder
	for _, c := range s {
		switch c {
		case '&':
			b.WriteString("&amp;")
		case '<':
			b.WriteString("&lt;")
		case '>':
			b.WriteString("&gt;")
		case '"':
			b.WriteString("&quot;")
		default:
			if c < 32 || c == 127 || c == 0x85 || c == 0x2028 || c == 0x2029 {
				fmt.Fprintf(&b, "&#x%02x;", c)
			} else {
				b.WriteRune(c)
			}
		}
	}
	return b.String()
}

const carriedName = `(?i:(/?(?:scoped-rules|fx-context-update|fx-skill-used)))`

var carriedTag = regexp.MustCompile("<" + carriedName)
var escapedCarriedTag = regexp.MustCompile("&lt;" + carriedName)

func UnescapeCarriedTags(text string) string {
	if !strings.Contains(text, "&lt;") {
		return text
	}
	return escapedCarriedTag.ReplaceAllString(text, "<$1")
}

// EscapeCarriedTags distinguishes literal tool and file content from notes
// added by the host at a conversation boundary.
func EscapeCarriedTags(text string) string {
	if !strings.Contains(text, "<") || !carriedTag.MatchString(text) {
		return text
	}
	return carriedTag.ReplaceAllString(text, "&lt;$1")
}
