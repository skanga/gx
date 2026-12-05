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
	if rows := viewportRows("", d.entries, true, 12, 3); !slices.Equal(rows, []string{"two", "tool", "next"}) {
		t.Fatal(rows)
	}
	if rows := viewportRows("reply> ", d.entries[2:], false, 12, 3); !slices.Equal(rows, []string{"reply> old", "tool", "next"}) {
		t.Fatal(rows)
	}
}
