package terminal

import (
	"slices"
	"strings"
	"testing"

	"gx/internal/syntax"
)

// Port the break cases from fx's info_panel_presentation.zig.
func TestStatusValueWrap(t *testing.T) {
	for _, tc := range []struct {
		value string
		width int
		want  []string
	}{
		{"aaaa  bbbb", 5, []string{"aaaa", "bbbb"}},
		{"aaaa   bbbb", 6, []string{"aaaa", "bbbb"}},
		{"aaaaa  bbbb", 5, []string{"aaaaa", "bbbb"}},
		{"aaaa   ", 5, []string{"aaaa"}},
		{"   bbbbbbbb", 5, []string{"  ", "bbbbb", "bbb"}},
		{"/tmp/aaaa/  bbbb", 10, []string{"/tmp/aaaa/", "bbbb"}},
		{"界  bb", 1, []string{"界", "b", "b"}},
		{"aaaa  bbbb  cccc  dddd  eeee", 11, []string{"aaaa  bbbb", "cccc  dddd", "eeee"}},
		{"aaaa   bbbb   cccc   dddd", 12, []string{"aaaa   bbbb", "cccc   dddd"}},
	} {
		var got []string
		for rest := tc.value; rest != ""; {
			line, next := statusBreak(rest, tc.width)
			if len(next) >= len(rest) {
				t.Fatalf("no progress at %q", rest)
			}
			got = append(got, line)
			rest = next
		}
		if !slices.Equal(got, tc.want) {
			t.Errorf("%q: got %q, want %q", tc.value, got, tc.want)
		}
	}
}

func TestStatusPanelColumns(t *testing.T) {
	fields := []statusField{{"Model", "fixture"}, {"Workspace", "/tmp/aaaa/bbbb"}}
	rows := statusPanelRows(fields, 23, syntax.Palette{})
	if !slices.Equal(rows, []string{"  Model      fixture", "  Workspace  /tmp/aaaa/", "             bbbb"}) {
		t.Fatalf("%q", rows)
	}
	fields = append(fields, statusField{"Auth", "account\x1b[31m界\n👩‍💻"})
	for width := 2; width <= 80; width++ {
		rows := statusPanelRows(fields, width, syntax.Palette{})
		for _, line := range rows {
			if strings.ContainsAny(line, "\n\x1b") || blockWidth(line) > width {
				t.Fatalf("width %d: %q", width, line)
			}
		}
		if !strings.Contains(strings.Join(rows, ""), "👩‍💻") {
			t.Fatalf("lost grapheme at %d: %q", width, rows)
		}
	}
}
