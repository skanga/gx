package terminal

import (
	"slices"
	"testing"
)

func TestViewportUsesOnlyVisibleHistory(t *testing.T) {
	var d transcriptDisplay
	d.append("earlier\n", func(int) string { t.Fatal("rendered offscreen history"); return "" })
	d.append("reply> ", nil)
	d.append("old\n", func(int) string { return "one\ntwo\n" })
	d.append("tool\nnext\n", nil)
	text := viewportText("", d.entries, true, 12, 3)
	if rows := projectViewport(text, false, 12, 4).rows; !slices.Equal(rows, []string{"two", "tool", "next"}) {
		t.Fatal(rows)
	}
	text = viewportText("reply> ", d.entries[2:], false, 12, 3)
	if rows := projectViewport(text, false, 12, 4).rows; !slices.Equal(rows, []string{"reply> old", "tool", "next"}) {
		t.Fatal(rows)
	}
}

func TestOpenReplyLineAtViewportEdge(t *testing.T) {
	const body = "one\ntwo\npartial"
	visible := projectViewport(body, false, 10, 2)
	if !visible.open || !slices.Equal(visible.rows, []string{"two", "partial"}) {
		t.Fatal(visible)
	}
	draft := projectViewport(body, true, 10, 2)
	if draft.open || draft.pending != "partial" || !slices.Equal(draft.rows, []string{"two"}) {
		t.Fatal(draft)
	}
}
