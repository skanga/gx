package terminal

import (
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"

	"gx/internal/syntax"
)

// Ported from fx/src/ui/approval_screen.zig and fx/src/core/output/diff.zig.
// See notices/fx-LICENSE.
func TestReviewChangedWords(t *testing.T) {
	palette, ok := syntax.ShippedPalette("geist", false, true)
	if !ok {
		t.Fatal("missing Geist theme")
	}
	r := fileReview{patch: "--- a/test\n+++ b/test\n@@ -1 +1 @@\n-let x = 1;\n+let x = 2;\n"}
	r.loadRows(80, 1, palette)
	if len(r.rows) != 1 || !strings.Contains(r.rows[0].text, "let x = \x1b[48;2;18;54;27m2\x1b[39m\x1b[49m") {
		t.Fatalf("added row alone: %v", r.rows)
	}
	r.loadRows(80, 10, palette)
	if len(r.rows) != 5 || !strings.Contains(r.rows[1].text, "let x = \x1b[48;2;42;19;20m1\x1b[39m\x1b[49m") {
		t.Fatalf("removed row: %v", r.rows)
	}
	for _, row := range r.rows[2:] {
		if row.changed || strings.Contains(row.text, "\x1b") {
			t.Fatalf("header styled as edit: %q", row.text)
		}
	}
	r.loadRows(80, 10, syntax.Palette{})
	if r.rows[0].text != "+let x = 2;" || r.rows[1].text != "-let x = 1;" {
		t.Fatalf("color disabled: %v", r.rows)
	}
}

func TestReviewWrappedWords(t *testing.T) {
	p, ok := syntax.ParsePalette([]byte(`{"type":"dark","colors":{"diffEditor.insertedTextBackground":"#123456","diffEditor.removedTextBackground":"#654321"}}`), true)
	if !ok {
		t.Fatal("editor palette")
	}
	r := fileReview{patch: "--- a/test\n+++ b/test\n@@ -1 +1 @@\n-aaaaaaaXXXXbbbb\n+aaaaaaaYYYYbbbb\n"}
	r.loadRows(10, 4, p)
	for i, want := range []string{"\x1b[48;2;18;52;86mYY", "\x1b[48;2;18;52;86mYY", "\x1b[48;2;101;67;33mXX", "\x1b[48;2;101;67;33mXX"} {
		row := r.rows[i]
		if !row.changed || blockWidth(row.text) > 10 || !strings.Contains(row.text, want) || !strings.Contains(row.text, "\x1b[49m") && !strings.HasSuffix(row.text, "\x1b[0m") {
			t.Fatalf("row %d: %q", i, row.text)
		}
	}
}

func TestReviewSpanBoundaries(t *testing.T) {
	for _, pair := range [][3]string{{"aéz", "aêz", "é"}, {"e\u0301x", "e\u0302x", "e\u0301"}, {"a世b", "a界b", "世"}, {"ab", "axb", ""}, {"axb", "ab", "x"}, {"abc", "xyz", ""}, {"same", "same", ""}} {
		lo, hi := reviewSpan(pair[0], pair[1])
		if got := pair[0][lo:hi]; got != pair[2] || !utf8.ValidString(got) {
			t.Errorf("%q against %q marked %q", pair[0], pair[1], got)
		}
	}
	r := fileReview{patch: "--- a/test\n+++ b/test\n@@ -1 +1 @@\n-foo\x1b[5m\n+foo\x1b[6m"}
	r.loadRows(80, 2, syntax.Off())
	for _, row := range r.rows {
		if strings.Contains(row.text, "\x1b[5m") || strings.Contains(row.text, "\x1b[6m") {
			t.Fatalf("file control rendered: %q", row.text)
		}
	}
}

func TestReviewPairsEqualRunsOnly(t *testing.T) {
	for _, n := range []int{1, 2, 16, 17} {
		var patch strings.Builder
		for _, sign := range []string{"-", "+"} {
			for i := 0; i < n; i++ {
				fmt.Fprintf(&patch, "%s%s%d\n", sign, sign, i)
			}
		}
		text := patch.String()
		for pos := 0; pos < len(text); {
			line, tail, _ := strings.Cut(text[pos:], "\n")
			other, ok := pairedReviewLine(text, pos)
			if ok != (n <= 16) || ok && (other[0] == line[0] || other[1:] != line[2:]) {
				t.Errorf("run %d line %s paired with %q", n, line, other)
			}
			pos = len(text) - len(tail)
		}
	}
	for _, patch := range []string{"-a\n-b\n+c", "-a\n+b\n+c", "-a\n b\n+c"} {
		if _, ok := pairedReviewLine(patch, 0); ok {
			t.Errorf("unexpected pair in %q", patch)
		}
	}
}

func TestSavedReviewTheme(t *testing.T) {
	patch := "diff a/x b/x\n--- a/x\n+++ b/x\n@@ -1 +1 @@\n-foo=1\n+foo=2\n"
	raw := patch + patch + "\nShell activity\n+untrusted\x1b[5m"
	plain := paintPatch(raw, syntax.Palette{})
	if plain != clean(raw) {
		t.Fatal(plain)
	}
	styled := paintPatch(raw, syntax.Off())
	if strings.Count(styled, "\x1b[1;32m2") != 2 || strings.Count(styled, "--- a/x\n+++ b/x") != 2 || !strings.HasSuffix(styled, "+untrusted�[5m") {
		t.Fatalf("patch %q", styled)
	}
	entry := transcriptEntry{patch: true, text: patch}
	pager := transcriptPager{entries: []transcriptEntry{entry}, width: 80, palette: syntax.Off(), color: true}
	pager.cache = make(map[int][]string)
	if got := strings.Join(pager.rowsAt(0), "\n") + "\n"; got != paintPatch(patch, syntax.Off()) {
		t.Fatalf("transcript %q", got)
	}
}
