package terminal

import (
	"strings"
	"testing"
)

// These are wire reports from the fx input runtime tests. Exercise the
// reader so the ordinary shortcut fallback also participates in decoding.
func TestKeypadReports(t *testing.T) {
	for _, tc := range []struct {
		report string
		want   key
	}{
		{"[57412;1:2u", '-'}, {"[57412;2u", '-'}, {"[57400;129u", '1'},
		{"[57410;3u", 0}, {"[57412;17u", 0}, {"[57412;1:3u", 0},
		{"[98;5u", 2}, {"[27;5;101~", 5}, {"[102;6u", selectRight},
		{"[97;6u", selectHome}, {"[98;4u", selectWordLeft}, {"[98;5:u", 0},
		{"[57412;1:12u", 0}, {"[57412;1:u", 0}, {"[57416u", 0},
		{"[57414;5u", 13}, {"[57414;2u", insertNewline}, {"[57414;3u", insertNewline},
		{"[57417;1u", left}, {"[57417;5u", wordLeft}, {"[57419;2u", selectUp},
		{"[57420;9u", draftEnd}, {"[57421u", pageUp}, {"[57422u", pageDown},
		{"[57426u", del}, {"[57426;2u", 0}, {"[57426;3u", deleteWordRight},
		{"[57426;9u", 11}, {"[57352u", up}, {"[57353;5u", down},
		{"[127u", 127}, {"[9u", 9}, {"[13u", 13}, {"Op", '0'}, {"Ol", ','}, {"OM", 13},
	} {
		events := make(chan inputEvent, 4)
		readInput(strings.NewReader("\x1b"+tc.report), true, events, make(chan struct{}))
		ev := <-events
		if ev.key != tc.want || tc.want != 0 && (ev.ignoredKey || ev.eof) {
			t.Errorf("report %q decoded to %+v, want %v", tc.report, ev, tc.want)
		}
	}
}
