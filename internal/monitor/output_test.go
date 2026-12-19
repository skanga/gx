package monitor

import (
	"gx/internal/model"
	"strings"
	"testing"
	"time"
)

func TestOutputComposition(t *testing.T) {
	for _, tc := range []struct{ raw, want string }{
		{"build ok\r\nlint ok\n", "build ok\nlint ok"},
		{strings.Repeat("ok\n", 25), strings.Repeat("ok\n", 20) + "+5 more lines"},
		{strings.Repeat("abc\n", 21), strings.Repeat("abc\n", 20) + "+1 more line"},
		{strings.Repeat(strings.Repeat("x", 199)+"\n", 15), strings.Repeat(strings.Repeat("x", 199)+"\n", 10) + "+5 more lines"},
		{strings.Repeat("界", 1000), strings.Repeat("界", 682)},
		{"\x1b[31m\xff\u0080\u202e", `\x1b[31m\xff\u{0080}\u{202e}`},
		{strings.Repeat("\x01", 513) + "\nend", strings.Repeat(`\x01`, 511) + "...\n+1 more line"},
	} {
		if got := compose(tc.raw); got != tc.want {
			t.Fatalf("got %q, want %q", got, tc.want)
		}
	}
}

func TestEventTimingAndFinalOutput(t *testing.T) {
	var e Events
	at := time.Unix(100, 0)
	e.Observe("ok\n", nil, at, EventGap)
	e.Observe("ok\n", nil, at.Add(time.Second), EventGap)
	e.Observe("", nil, at.Add(EventGap), EventGap)
	if len(e.held) != 1 {
		t.Fatal(e.held)
	}
	e.Observe("new", nil, at.Add(EventGap+time.Second), EventGap)
	if len(e.held) != 1 {
		t.Fatal("repeat failed to reset timer")
	}
	e.Observe(" line", nil, at.Add(-time.Second), EventGap)
	code := 42
	e.Observe("la", nil, at, EventGap)
	e.Observe("st", &model.CommandResult{ExitCode: &code}, at, EventGap)
	e.Observe("", &model.CommandResult{}, at, EventGap)
	if len(e.held) != 3 || e.held[1].text != "new line" || e.held[2].text != "last\nmonitor ended: the command exited with code 42" {
		t.Fatal(e.held)
	}
}

func TestMonitorEarlyExit(t *testing.T) {
	signal := 15
	if got := EarlyExit("oops\x1b\n", model.CommandResult{Signal: &signal}); got != "monitor not started: the command ended within 2 seconds; it was killed by signal 15. Its output:\noops\\x1b" {
		t.Fatal(got)
	}
	if got := EarlyExit("\n", model.CommandResult{}); got != "monitor not started: the command ended within 2 seconds and printed nothing; it is no longer running. Fix the command, or run it with the shell tool to see why." {
		t.Fatal(got)
	}
}
