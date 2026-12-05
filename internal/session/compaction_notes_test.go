package session

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestToolNotesAndRanges(t *testing.T) {
	src := noteSources{firstTurn: 3, lastTurn: 4, firstTool: 8, lastTool: 10, failed: map[int]bool{8: true, 10: true}, text: []string{"source lib/main.go v1.2.3 foo bar", "ran go test"}}
	raw := "Turn 3 was slow.\n**Turn 3:**\nIn-between: read lib/main.go\n  and ran go test.\nT8–T9: commands passed.\nT10 (shell) - succeeded with absent.go\nT11: outside window\nOpen:\nO1 (M3): check."
	rest, works, tools := splitWorkNotes(raw, src)
	if !strings.Contains(rest, "Turn 3 was slow.") || !strings.Contains(rest, "O1") || len(tools) != 2 {
		t.Fatal(rest, tools)
	}
	if works[3] != "read lib/main.go and ran go test." || tools[8] != "T8–T9: commands passed." || !strings.Contains(tools[10], "absent.go; T10 failed]") {
		t.Fatal(works, tools)
	}
	if got := src.checked("ran /src/lib/main.go:52 using `foo(bar)` in v1.2.3", 0); strings.Contains(got, "[check:") {
		t.Fatal(got)
	}
	if got := src.checked("T10 failed then reran", 10); strings.Contains(got, "[check:") {
		t.Fatal(got)
	}
	if got := clipNote(strings.Repeat("測試", 100), 299); len(got) > 299 || !utf8.ValidString(got) {
		t.Fatal(got)
	}
}
