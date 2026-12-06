package terminal

import (
	"reflect"
	"testing"
)

func TestFilledMessageWrapsWordsInsideBothEdges(t *testing.T) {
	const fill = "\x1b[48;5;236m"
	rows := userMessageRows("abcdefghi klmnopqrstuv", "┃", fill, 24)
	want := []string{
		"┃" + fill + " \x1b[1mabcdefghi            \x1b[0m",
		"┃" + fill + " \x1b[1mklmnopqrstuv         \x1b[0m",
	}
	if !reflect.DeepEqual(rows, want) {
		t.Fatalf("rows = %q, want %q", rows, want)
	}
}
