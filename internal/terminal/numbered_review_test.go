package terminal

import (
	"strings"
	"testing"

	"gx/internal/model"
	"gx/internal/syntax"
)

func reviewLines(r *fileReview) []string {
	lines := make([]string, len(r.rows))
	for i, row := range r.rows {
		lines[len(lines)-1-i] = row.text
	}
	return lines
}

// Ported from fx/src/ui/approval_screen.zig.
func TestNumberedReviewContext(t *testing.T) {
	leading, trailing := strings.Repeat("lead\n", 8), strings.Repeat("tail\n", 8)
	var r fileReview
	added, removed := r.setSource(model.Edit{Before: leading + "old\n" + trailing, After: leading + "new\nextra\n" + trailing})
	r.loadRows(80, 40, syntax.Palette{})
	lines := reviewLines(&r)
	if added != 2 || removed != 1 || len(lines) != 15 || strings.TrimSpace(lines[0]) != "⋯ 3 unchanged lines ⋯" || lines[14] != lines[0] {
		t.Fatal(added, removed, lines)
	}
	for i, want := range map[int]string{1: "4   lead", 6: "9 - old", 7: "9 + new", 8: "10 + extra", 9: "11   tail", 13: "15   tail"} {
		if strings.TrimSpace(lines[i]) != want {
			t.Fatalf("line %d: %q want %q", i, lines[i], want)
		}
	}
	for i, row := range r.rows {
		if row.changed != (i >= 6 && i <= 8) {
			t.Fatalf("incorrect approval evidence on row %d", i)
		}
	}
}

func TestNumberedReviewWrapAndResize(t *testing.T) {
	var r fileReview
	r.setSource(model.Edit{After: "abcdefgh\n"})
	r.loadRows(12, 1, syntax.Palette{})
	if got := strings.Join(reviewLines(&r), "\n"); got != "      1 + ab\n          cd\n          ef\n          gh" {
		t.Fatalf("%q", got)
	}
	r.loadRows(40, 1, syntax.Palette{})
	if len(r.rows) != 1 || r.rows[0].text != "      1 + abcdefgh" {
		t.Fatal(r.rows)
	}
}

func TestNumberedReviewStyles(t *testing.T) {
	var r fileReview
	r.setSource(model.Edit{Before: "\x1b[31mred\n", After: "\x1b[32mred\n"})
	p, ok := syntax.ParsePalette([]byte(`{"colors":{"diff_added":{"bg":"#123456"},"diff_added_word":"#123abc","diff_removed_word":"#456def"}}`), true)
	if !ok {
		t.Fatal("palette")
	}
	r.loadRows(80, 2, p)
	if strings.Contains(r.rows[0].text, "\x1b[32m") || !strings.Contains(r.rows[0].text, "\\x1b[3\x1b[38;2;18;58;188m2") || !strings.Contains(r.rows[1].text, "\\x1b[3\x1b[38;2;69;109;239m1") {
		t.Fatal(r.rows)
	}
	r.loadRows(14, 5, p)
	for _, row := range r.rows[:3] {
		if blockWidth(row.text) != 14 || !strings.Contains(row.text, "\x1b[48;2;18;52;86m") || !strings.HasSuffix(row.text, "\x1b[49m") {
			t.Fatalf("background %q", row.text)
		}
	}
}

func TestNumberedReviewTail(t *testing.T) {
	var r fileReview
	r.setSource(model.Edit{After: strings.Repeat("row\n", 100000)})
	r.loadRows(50, 3, syntax.Palette{})
	if len(r.runs) != 1 || len(r.rows) != 3 || strings.TrimSpace(r.rows[0].text) != "100000 + row" || strings.TrimSpace(r.rows[2].text) != "99998 + row" {
		t.Fatal(len(r.runs), r.rows)
	}
}
