package provider

import (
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

func safeCallText(s string, limit int) string {
	return model.SafeCallText(s, limit)
}
