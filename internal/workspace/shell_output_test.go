package workspace

import (
	"strings"
	"testing"
)

func TestShellFailureAdvice(t *testing.T) {
	for _, tc := range []struct {
		code   int
		output string
		whole  bool
		want   string
	}{
		{1, "zsh:1: unmatched '\n", true, zshParseAdvice},
		{1, "(eval):1: parse error near ')'\r\n", true, zshParseAdvice},
		{1, "(eval):1: unmatched '\n", false, ""},
		{1, "RAN\n(eval):1: unmatched '\n", true, ""},
		{2, "/bin/dash: 1: Syntax error: Unterminated quoted string\n", true, lineParseAdvice},
		{2, "/dev/fd/0: eval: line 2: unexpected EOF while looking for matching quote", false, lineParseAdvice},
		{2, "/dev/fd/0: line 3: syntax error: operand expected", true, ""},
		{1, "zsh:2: parse error: condition expected: $a", true, ""},
		{3, "./build.sh: eval: line 4: unexpected EOF while looking for matching quote", true, ""},
		{1, "main.c:4:5: error: syntax error", true, ""},
		{2, "grep: unknown option\nUsage: grep [-i] pattern\n", true, usageAdvice},
		{64, "\n  Usage: ls [-a]", true, usageAdvice},
		{1, "1\n2\n3\n4\nusage: too late", true, ""},
		{0, "usage: grep", true, ""},
		{1, "--- FAIL: TestAddition", true, ""},
	} {
		if got := shellFailureAdvice(tc.code, tc.output, tc.whole); got != tc.want {
			t.Errorf("output %q: got %q, want %q", tc.output, got, tc.want)
		}
	}
}

func TestShellOutputKeepsHeadAndTail(t *testing.T) {
	source := strings.Repeat("abcdef", outputLimit/2) + "TAIL"
	for _, n := range []int{1, 14, outputLimit / 2, outputLimit - 1, len(source)} {
		var buf shellOutput
		for at := 0; at < len(source); at += n {
			buf.Write([]byte(source[at:min(at+n, len(source))]))
		}
		s := buf.text()
		if !strings.HasPrefix(s, source[:outputLimit/2]) || !strings.HasSuffix(s, source[len(source)-outputLimit/2:]) || !strings.Contains(s, "bytes omitted") {
			t.Fatalf("bad capture for chunk size %d", n)
		}
	}
	var exact shellOutput
	exact.Write([]byte(source[:outputLimit]))
	if exact.text() != source[:outputLimit] {
		t.Fatal("output at cap changed")
	}
}
