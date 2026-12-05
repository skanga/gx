package provider

import (
	"fmt"
	"strings"

	"gx/internal/model"
)

func assistantReply(content, id, requested, served string) model.Message {
	msg := model.Message{Role: "assistant", Content: content, GenerationID: safeCallText(id, 256)}
	if differentServedModel(requested, served) {
		msg.RequestedModel = safeCallText(requested, 4096)
		msg.ServedModel = safeCallText(served, 256)
	}
	return msg
}

// Servers often resolve a model alias to a dated snapshot of the same model.
func differentServedModel(requested, served string) bool {
	lowerASCII := func(s string) string {
		return strings.Map(func(r rune) rune {
			if r >= 'A' && r <= 'Z' {
				return r + 'a' - 'A'
			}
			return r
		}, s)
	}
	requested, served = lowerASCII(requested), lowerASCII(served)
	if served == "" || requested == served {
		return false
	}
	suffix, ok := strings.CutPrefix(served, requested+"-")
	if !ok {
		return true
	}
	digits := false
	for _, r := range suffix {
		if r >= '0' && r <= '9' {
			digits = true
		} else if r != '-' {
			return true
		}
	}
	return !digits
}

// Bound names at complete escape and UTF-8 boundaries before saving or displaying them.
func safeCallText(s string, limit int) string {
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
