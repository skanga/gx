package terminal

import (
	"strings"
	"testing"

	"gx/internal/syntax"

	"github.com/rivo/uniseg"
)

func TestAskMarkdownStream(t *testing.T) {
	const source = "# Findings\n\nCalibration **bold** line.\n\n- first item\n- second item\n\n---\n\n| Name | Value |\n| --- | --- |\n| one | two |\n\n```go\nconst example = \"**literal**\"\n```\nSee [docs](https://example.com) and foo_bar_baz."
	render := func(chunks []string) string {
		var out strings.Builder
		m := MarkdownStream{out: &out}
		for _, chunk := range chunks {
			m.Push(chunk)
		}
		m.Finish()
		return out.String()
	}
	want := render([]string{source})
	for _, word := range []string{"Findings", "Calibration bold line.", "• first item", "┌──────┬───────┐", "│ one  │ two   │", "─ go ─", "const example = \"**literal**\"", "See docs and foo_bar_baz.\n"} {
		if !strings.Contains(want, word) {
			t.Fatal(word, want)
		}
	}
	for _, word := range []string{"# Findings", "**bold**", "https://", "| Name", "```", "\x1b"} {
		if strings.Contains(want, word) {
			t.Fatal(word, want)
		}
	}
	for i := 0; i < len(source); i++ {
		if got := render([]string{source[:i], source[i:]}); got != want {
			t.Fatalf("split at %d:\n%s\nwant:\n%s", i, got, want)
		}
	}
	if got := render(strings.Split(source, "")); got != want {
		t.Fatalf("character chunks:\n%s", got)
	}
}

func TestAskMarkdownPartialAndColor(t *testing.T) {
	var out strings.Builder
	m := MarkdownStream{out: &out, color: true, palette: syntax.Builtin(false)}
	m.Push("Streaming **bold")
	if got := out.String(); got != "Streaming " {
		t.Fatal(got)
	}
	m.Push(" words** and then more")
	if !strings.Contains(out.String(), "\x1b[1mbold words\x1b[0m") {
		t.Fatal(out.String())
	}
	m.Push(" [docs](https://example.com) &#27;[31m\n")
	m.Push("unfinished `code")
	m.Finish()
	got := out.String()
	if !strings.Contains(got, "\x1b]8;;https://example.com\x1b\\") || strings.Contains(got, "\x1b[31m") || !strings.HasSuffix(got, "unfinished `code\n") {
		t.Fatal(got)
	}
}

func TestAskTableFitsTerminal(t *testing.T) {
	for _, width := range []int{8, 24, 50} {
		var out strings.Builder
		m := MarkdownStream{out: &out, width: func() int { return width }}
		m.Push("| Name | Changed files |\n|---|---|\n| 日本 | ab/verylongpath/withoutspaces **updated** |\n")
		m.Finish()
		for _, line := range strings.Split(out.String(), "\n") {
			if uniseg.StringWidth(line) > width || strings.Contains(line, "**") {
				t.Fatalf("%d: %q", width, line)
			}
		}
		if (width >= 24) != strings.Contains(out.String(), "┌") {
			t.Fatal(width, out.String())
		}
	}
}

func TestUnlabeledFenceAtEndOfResponse(t *testing.T) {
	for _, ending := range []string{"\n```\n", ""} {
		var out strings.Builder
		m := MarkdownStream{out: &out, color: true, palette: syntax.Builtin(false)}
		m.Push("```\npackage main\n")
		m.Push("func main() {}" + ending)
		m.Finish()
		if got := out.String(); !strings.HasPrefix(got, "─ go ─\n\x1b[38;5;252mpackage\x1b[39m") || strings.Count(got, "func") != 1 {
			t.Fatal(got)
		}
	}
}

func TestAskMarkdownQuoteAndListBlocks(t *testing.T) {
	const source = "# Title ###\n- [ ] pending **task**\n+ [X] completed\n  * [x]\n• [ ]\n- [x]literal\n1. [ ] first\n   12) [X] nested\n   continuation\n\n> > source\\\nlazy **second** line\n> ## Heading ##\noutside\n> - [ ] quoted\nplain\\\\\n> quote\n---\noutside\n- - -\n    ```text\n    - [x] literal\\\n  line two\n    ```\nEOF\\"
	const want = "Title\n☐ pending task\n✓ completed\n  ✓\n☐\n• [x]literal\n  1. ☐ first\n      12) ✓ nested\n     continuation\n\n│ │ source\n│ │ lazy second line\n│ Heading\noutside\n│ ☐ quoted\nplain\\\n│ quote\n────────────────────\noutside\n────────────────────\n─ text ─\n- [x] literal\\\nline two\nEOF\\\n"
	render := func(parts []string) string {
		var out strings.Builder
		m := MarkdownStream{out: &out, width: func() int { return 20 }}
		for _, s := range parts {
			m.Push(s)
		}
		m.Finish()
		return out.String()
	}
	if got := render([]string{source}); got != want {
		t.Fatalf("got %q\nwant %q", got, want)
	}
	for i := range source {
		if got := render([]string{source[:i], source[i:]}); got != want {
			t.Fatalf("split %d: %q", i, got)
		}
	}
	if got := render(strings.Split(source, "")); got != want {
		t.Fatal(got)
	}
}

func TestAskBlockWrapping(t *testing.T) {
	for _, tc := range []struct {
		width        int
		source, want string
	}{
		{18, "> > alpha beta gamma delta", "│ │ alpha beta\n│ │ gamma delta"},
		{7, "- abcdefghijkl", "• abcde\n  fghij\n  kl"},
		{10, "12) abcdefghij", " 12) abcde\n     fghij"},
		{10, "  * abcdefghij", "  • abcdef\n    ghij"},
		{13, "1. [x] alpha beta", "  1. ✓ alpha\n       beta"},
		{7, "> 漢字漢字", "│ 漢字\n│ 漢字"},
		{5, "> > 漢字", "│ │ \n漢字"},
		{6, "- e\u0301e\u0301e\u0301e\u0301e\u0301", "• e\u0301e\u0301e\u0301e\u0301\n  e\u0301"},
	} {
		var out strings.Builder
		m := MarkdownStream{out: &out, width: func() int { return tc.width }}
		m.Push(tc.source)
		m.Finish()
		if got := out.String(); got != tc.want+"\n" {
			t.Errorf("width %d: %q; want %q", tc.width, got, tc.want)
		}
	}
}

func TestWrappedLinkClosesBeforeQuoteRail(t *testing.T) {
	var out strings.Builder
	m := MarkdownStream{out: &out, color: true, width: func() int { return 8 }}
	m.Push("> [one two three](https://example.com)")
	m.Finish()
	link := "\x1b]8;;https://example.com\x1b\\"
	rows := strings.Split(strings.TrimSuffix(out.String(), "\n"), "\n")
	if len(rows) != 3 {
		t.Fatalf("expected three linked rows, got %q", rows)
	}
	for _, line := range rows {
		if !strings.HasPrefix(line, "\x1b[2m│ \x1b[22m") || strings.Count(line, link) != 1 || strings.Count(line, closeBlockLink) != 1 {
			t.Fatal(line)
		}
	}
}

func TestQuoteFitsNarrowColumns(t *testing.T) {
	for width := 1; width <= 7; width++ {
		var out strings.Builder
		m := MarkdownStream{out: &out, width: func() int { return width }}
		body := "abcdefghijkl"
		if width >= 2 {
			body = "漢字abcdef"
		}
		m.Push("> > " + body)
		m.Finish()
		var recovered strings.Builder
		for _, row := range strings.Split(strings.TrimSuffix(out.String(), "\n"), "\n") {
			if n := uniseg.StringWidth(row); n > width {
				t.Fatalf("%d columns: %q occupies %d", width, row, n)
			}
			recovered.WriteString(strings.TrimLeft(row, " │"))
		}
		if recovered.String() != body {
			t.Fatal(width, out.String())
		}
	}
}

func TestEditorThemeMarkdown(t *testing.T) {
	palette, ok := syntax.ParsePalette([]byte(`{"colors":{"textLink.foreground":"#123","terminal.ansiCyan":"#456","terminal.ansiGreen":"#789"},"tokenColors":[{"scope":"markup.quote","settings":{"foreground":"#abc"}},{"scope":"punctuation.definition.list","settings":{"foreground":"#def"}}]}`), true)
	if !ok {
		t.Fatal("theme rejected")
	}
	var out strings.Builder
	m := NewMarkdownStream(&out, true, palette, nil)
	m.Push("> quoted\n\n- list\n- [x] done\n\n`code` and [link](https://example.com)\n")
	m.Finish()
	for _, want := range []string{"\x1b[38;2;170;187;204m│", "\x1b[38;2;221;238;255m•", "\x1b[38;2;119;136;153m✓", "\x1b[38;2;68;85;102mcode", "\x1b[38;2;17;34;51mlink"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("missing %q in %q", want, out.String())
		}
	}
}
