package terminal

import (
	"slices"
	"testing"

	"gx/internal/syntax"
	"gx/internal/workspace"
)

func TestDraftVisualRows(t *testing.T) {
	for _, tc := range []struct {
		text string
		cols int
		want []string
	}{
		{"hello brave world", 12, []string{"hello ", "brave ", "world"}},
		{"abcde    f", 7, []string{"abcde", "f"}},
		{"abcde\n\n", 6, []string{"abcd", "e", "", ""}},
		{"🇺🇸🇫🇷a", 6, []string{"🇺🇸🇫🇷", "a"}},
		{"a\tb", 10, []string{"a     b"}},
	} {
		var c composer
		c.setDraft(tc.text)
		rows := c.visualRows(tc.cols, tc.cols-2)
		var got []string
		for i, row := range rows {
			got = append(got, c.displayRow(row, syntax.Palette{}))
			if draftRowAt(rows, row.start) != i {
				t.Fatal(rows)
			}
		}
		if !slices.Equal(got, tc.want) {
			t.Errorf("%q: got %q, want %q", tc.text, got, tc.want)
		}
	}
}

func TestDraftSoftBoundaryAndAtomicSkill(t *testing.T) {
	var c composer
	c.setDraft("a $deploy z")
	c.bound = []boundSkill{{start: 2, skill: workspace.Skill{Name: "deploy"}}}
	c.layoutDraft(7, 5)
	if len(c.rows) != 3 || c.rows[1].start != 2 || c.displayRow(c.rows[1], syntax.Palette{}) != "deplo" {
		t.Fatal(c.rows)
	}
	c.cursor = len(c.text)
	c.edit(up)
	if c.cursor != 2 {
		t.Fatal("inside oversized skill", c.cursor)
	}
	c.edit(up)
	if c.cursor != 1 {
		t.Fatal("lost preferred column", c.cursor)
	}
	c.setDraft("abcdef")
	c.layoutDraft(6, 4)
	c.cursor = 4
	c.edit(up)
	if c.cursor != 0 {
		t.Fatal("soft boundary belongs to following row", c.cursor)
	}
}

func TestPageMovementAcrossWrappedRows(t *testing.T) {
	var c composer
	c.setDraft("abcdefghij\nx\nabcdefghij")
	c.layoutDraft(7, 5)
	c.cursor = 3
	c.pageRows = 2
	c.edit(pageDown)
	if c.cursor != 12 {
		t.Fatal(c.cursor)
	} // the short middle line
	c.edit(selectPageDown)
	if lo, hi := c.selectedRange(); lo != 12 || hi != 21 {
		t.Fatalf("selected %d..%d", lo, hi)
	}
	c.edit(selectPageUp)
	if c.cursor != 12 || c.selecting {
		t.Fatalf("cursor %d, selecting %v", c.cursor, c.selecting)
	}
	c.edit(pageUp)
	c.edit(pageUp)
	if c.cursor != 3 {
		t.Fatal(c.cursor)
	}
}

// Mirrors fx's multiline prompt history navigation, including the draft
// set aside while browsing older prompts.
func TestRecallAfterMovingThroughDraftRows(t *testing.T) {
	const recent = "newer top\nnewer bottom"
	const draft = "draft\ntail"
	var c composer
	c.remember("older")
	c.remember(recent)
	c.setDraft(draft)
	for i, step := range []struct {
		k      key
		text   string
		cursor int
	}{
		{up, draft, 4}, {up, draft, 0}, {up, recent, len(recent)},
		{left, recent, len(recent) - 1}, {up, recent, len("newer top")},
		{up, recent, 0}, {up, "older", 5}, {down, recent, len(recent)}, {down, draft, len(draft)},
	} {
		c.layoutDraft(60, 58)
		c.edit(step.k)
		if string(c.text) != step.text || c.cursor != step.cursor {
			t.Fatalf("step %d got %q at %d, want %q at %d", i, string(c.text), c.cursor, step.text, step.cursor)
		}
	}
}
