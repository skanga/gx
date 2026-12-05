package terminal

import (
	"testing"
	"time"
)

func TestTurnClockCountsWorkAcrossOverlappingWaits(t *testing.T) {
	start := time.Unix(1, 0)
	at := func(seconds int) time.Time { return start.Add(time.Duration(seconds) * time.Second) }
	p := turnStatus{clock: turnClock{started: start}, phase: "Thinking", input: 10, output: 20}
	check := func(now time.Time, want string) {
		t.Helper()
		if got := p.label(now); got != want {
			t.Fatalf("at %v: got %q, want %q", now.Sub(start), got, want)
		}
	}
	check(at(12), "• Thinking (12s) (↑10 ↓20)")
	check(at(12).Add(500*time.Millisecond), "  Thinking (12s) (↑10 ↓20)")
	p.clock.wait(true, at(12))
	check(at(20), "• Thinking (12s) (↑10 ↓20)")
	p.compacting = at(20)
	p.clock.wait(true, at(20))
	check(at(23), "• Compacting 0% (3s)")
	p.clock.wait(true, at(23)) // approval closes during compaction
	p.compacting = time.Time{}
	p.clock.wait(false, at(40))
	check(at(42), "• Thinking (14s) (↑10 ↓20)")
	check(at(1108), "• Thinking (18m0s) (↑10 ↓20)")
	check(at(3691), "• Thinking (1h1m3s) (↑10 ↓20)")
}
