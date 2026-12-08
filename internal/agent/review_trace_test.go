package agent

import (
	"context"
	"testing"
	"time"
)

func TestReviewTraceRetention(t *testing.T) {
	a := new(Agent)
	child := &Agent{parentAgent: a}
	now := time.Now()
	trace := ReviewTrace{At: now, Origin: "subagent"}
	for i := 0; i < 19; i++ {
		trace.sent(now, context.DeadlineExceeded)
	}
	trace.sent(now, nil)
	child.reviewHistoryStore().finish(trace, false, nil)
	for i := 0; i < 35; i++ {
		child.recordReusedReview("cached", "shell", `{"error":{"reason":"review_caution"}}`)
	}
	for i := 0; i < 64; i++ {
		a.reviewHistoryStore().finish(ReviewTrace{At: now}, true, nil)
	}
	counts, recent, held := a.ReviewTraces()
	if counts.Reviews != 65 || counts.Reused != 35 || counts.Outcomes["clear"] != 64 || counts.Outcomes["caution"] != 1 || len(recent) != 64 || len(held) != 32 {
		t.Fatal(counts, len(recent), len(held))
	}
	if len(trace.Attempts) != 16 || trace.AttemptsOmitted != 4 || trace.Attempts[14].Result != "timed_out" || trace.Attempts[15].Result != "answered" {
		t.Fatal(trace)
	}
	if held[0].Origin != "subagent" || !held[0].Reused || held[0].ElapsedMS != nil || recent[0].Outcome != "clear" {
		t.Fatal(held[0], recent[0])
	}
}
