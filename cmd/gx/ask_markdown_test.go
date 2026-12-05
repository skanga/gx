package main

import (
	"strings"
	"testing"

	"github.com/rivo/uniseg"
)

func TestAskMarkdownStream(t *testing.T) {
	const source = "# Findings\n\nCalibration **bold** line.\n\n- first item\n- second item\n\n---\n\n| Name | Value |\n| --- | --- |\n| one | two |\n\n```go\nconst example = \"**literal**\"\n```\nSee [docs](https://example.com) and foo_bar_baz."
	render := func(chunks []string) string {
		var out strings.Builder
		m := markdownStream{out: &out}
		for _, chunk := range chunks {
			m.push(chunk)
		}
		m.finish()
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
	m := markdownStream{out: &out, color: true}
	m.push("Streaming **bold")
	if got := out.String(); got != "Streaming " {
		t.Fatal(got)
	}
	m.push(" words** and then more")
	if !strings.Contains(out.String(), "\x1b[1mbold words\x1b[0m") {
		t.Fatal(out.String())
	}
	m.push(" [docs](https://example.com) &#27;[31m\n")
	m.push("unfinished `code")
	m.finish()
	got := out.String()
	if !strings.Contains(got, "\x1b]8;;https://example.com\x1b\\") || strings.Contains(got, "\x1b[31m") || !strings.HasSuffix(got, "unfinished `code\n") {
		t.Fatal(got)
	}
}

func TestAskTableFitsTerminal(t *testing.T) {
	for _, width := range []int{8, 24, 50} {
		var out strings.Builder
		m := markdownStream{out: &out, width: func() int { return width }}
		m.push("| Name | Changed files |\n|---|---|\n| 日本 | ab/verylongpath/withoutspaces **updated** |\n")
		m.finish()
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
		m := markdownStream{out: &out, color: true}
		m.push("```\npackage main\n")
		m.push("func main() {}" + ending)
		m.finish()
		if got := out.String(); !strings.HasPrefix(got, "─ go ─\n\x1b[38;5;252mpackage\x1b[39m") || strings.Count(got, "func") != 1 {
			t.Fatal(got)
		}
	}
}

func TestAskMarkdownQuoteAndListBlocks(t *testing.T) {
	const source = "# Title ###\n- [ ] pending **task**\n+ [X] completed\n  * [x]\n• [ ]\n- [x]literal\n1. [ ] first\n   12) [X] nested\n   continuation\n\n> > source\\\nlazy **second** line\n> ## Heading ##\noutside\n> - [ ] quoted\nplain\\\\\n> quote\n---\noutside\n- - -\n    ```text\n    - [x] literal\\\n  line two\n    ```\nEOF\\"
	const want = "Title\n☐ pending task\n✓ completed\n  ✓\n☐\n• [x]literal\n  1. ☐ first\n      12) ✓ nested\n     continuation\n\n│ │ source\n│ │ lazy second line\n│ Heading\noutside\n│ ☐ quoted\nplain\\\n│ quote\n────────────\noutside\n────────────\n─ text ─\n- [x] literal\\\nline two\nEOF\\\n"
	render := func(parts []string) string {
		var out strings.Builder
		m := markdownStream{out: &out, width: func() int { return 12 }}
		for _, s := range parts {
			m.push(s)
		}
		m.finish()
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
