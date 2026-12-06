package model

import (
	"fmt"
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
