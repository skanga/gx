package acp

import "testing"

func TestPlainEditorText(t *testing.T) {
	for _, tc := range []struct{ raw, want string }{
		{"\x1b[31mred\x1b[0m\n", "red\n"},
		{"\x1bЯ\x1b€\x1b😀", "Я€😀"},
		{"\x1b(B\x1b[2Kok", "ok"},
		{"\x1b]8;id=a;https://example.org\aopen\x1b]8;;\x1b\\.", "[open](https://example.org)."},
		{"\x1b]8;;file:///tmp/log\x1b\\log", "[log](file:///tmp/log)"},
	} {
		if got := plainEditorText(tc.raw); got != tc.want {
			t.Errorf("plainEditorText(%q) = %q, want %q", tc.raw, got, tc.want)
		}
	}
}
