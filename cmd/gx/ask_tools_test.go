package main

import (
	"strings"
	"testing"
)

func TestEditRowKeepsCountsWhenClipped(t *testing.T) {
	g := askToolGroup{calls: []askToolRow{
		{key: "notes", kind: "edit", label: "Wrote very-long-release-note-file-name.md", status: "completed", added: 143, count: 1, writes: 1},
		{key: "projection", kind: "edit", label: "Edited tool_group_projection.zig", status: "completed", removed: 27, count: 1},
		{key: "projection", kind: "edit", label: "Edited tool_group_projection.zig", status: "completed", added: 12, removed: 3, count: 1},
	}}
	want := "● Edited files\n├ Wrote very-long-release-note-fil… +143\n└ Edited tool_group_p… +12/-30 · 2 edits"
	if got := g.text(40, false, false); got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
	colored := g.text(40, false, true)
	if askPlainText.Replace(colored) != want || !strings.Contains(colored, askAddedStyle+"+12"+askResetStyle+"/"+askRemovedStyle+"-30"+askResetStyle) {
		t.Fatal(colored)
	}
	if got := fitAskToolGroup(g.text(40, true, false), 40, 1); got != "● Edited files +155 -30" {
		t.Fatal(got)
	}
}
