package netdiag

import (
	"context"
	"testing"
	"time"
)

func TestTurnRollups(t *testing.T) {
	var h History
	record := func(id uint64, at int64, child bool, status int) {
		ctx := WithPosition(context.Background(), id, 2, child)
		c := NewCall(ctx, time.UnixMilli(at), "gateway", false)
		c.DurationMS = 3
		c.Status = status
		h.Record(c)
	}
	for id := uint64(1); id <= 18; id++ {
		record(id, 200, false, 200)
	}
	record(4, 100, true, 503)
	record(0, 50, false, 200)
	snap := h.Snapshot()
	if len(snap.Turns) != 16 || snap.Evicted != 2 || snap.Totals.Calls != 20 || snap.Turns[0].ID != 3 {
		t.Fatal(snap)
	}
	turn := snap.Turns[1]
	if turn.ID != 4 || turn.Calls != 2 || turn.SubagentCalls != 1 || turn.Errors != 1 || turn.TotalMS != 6 || turn.FirstStartedMS != 100 {
		t.Fatal(turn)
	}
	record(4, 90, false, 200)
	if snap.Turns[1] != turn {
		t.Fatal("snapshot changed after another call")
	}
}
