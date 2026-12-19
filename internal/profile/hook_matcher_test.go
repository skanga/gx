package profile

import (
	"strings"
	"testing"
)

func TestHookMatcherSyntaxAndByteSemantics(t *testing.T) {
	for _, pattern := range []string{`a{2}`, `(?i:a)`, `\b`, `\n`, `[\1]`, `[a-\d]`, `[z-a]`, `(||`, `a**`, `||`, strings.Repeat("(", 33) + "a" + strings.Repeat(")", 33), strings.Repeat("x", 1025)} {
		if _, err := compileHookPattern(pattern); err == nil {
			t.Errorf("accepted %q", pattern)
		}
	}
	for _, tt := range []struct {
		pattern, value string
		want           bool
	}{
		{"", "", true}, {"*", "", true}, {"Edit||Write", "MultiEdit", false}, {"Edit||Write", "Write", true},
		{`(?:Edit|Write)$`, "MultiEdit", true}, {`a\{2\}`, "a{2}", true},
		{`[a-c]x`, "dx", false}, {`[^a]b`, "cb", true}, {`[]a]`, "]", true},
		{`[\d\D]`, "a", true}, {`[^\d\D]`, "a", false},
		{`^\s$`, "\v", true}, {`^.$`, "\n", true}, {`^.$`, "é", false},
		{`^..$`, "é", true}, {`^...$`, "雪", true}, {`^[é]$`, "é", false},
		{strings.Repeat("(", 32) + "a" + strings.Repeat(")", 32), "a", true},
	} {
		pattern, err := compileHookPattern(tt.pattern)
		if err != nil {
			t.Errorf("%q: %v", tt.pattern, err)
			continue
		}
		h := Hook{pattern: pattern}
		if tt.pattern != "" {
			h.Matcher = &tt.pattern
		}
		if got := h.Matches(tt.value); got != tt.want {
			t.Errorf("%q matches %q = %t; want %t", tt.pattern, tt.value, got, tt.want)
		}
	}
}
