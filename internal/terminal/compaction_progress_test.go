package terminal

import (
	"testing"
	"time"
)

func TestCompactionProgressWaitsNotesAndRetries(t *testing.T) {
	now := time.Unix(1, 0)
	var p compactionProgress
	p.asked(now)
	advance := func(d time.Duration) { now = now.Add(d); p.observe(now) }
	check := func(want int64) {
		t.Helper()
		if got := p.percent(); got != want {
			t.Fatalf("got %d%% want %d%%", got, want)
		}
	}
	advance(time.Minute)
	check(24)
	advance(time.Hour)
	check(24)
	p.written(50, now)
	check(62)
	advance(time.Minute)
	check(62)
	p.asked(now)
	check(62)
	advance(time.Minute)
	check(71)
	p.written(25, now)
	check(71)
	p.written(100, now)
	check(99)
	p.saving = true
	check(100)
}
