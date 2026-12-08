package agent

import (
	"context"
	"strings"
	"testing"
	"time"

	"gx/internal/model"
	"gx/internal/permissions"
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
		child.recordReusedReview(model.Call{ID: "cached", Name: "shell"}, permissions.HeldReview{Result: `{"error":{"reason":"review_caution"}}`})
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

func TestReviewTracePayload(t *testing.T) {
	for _, tt := range []struct{ input, want string }{
		{`{"api_key":"secret value","command":"ls"}`, `{"api_key":"[redacted]","command":"ls"}`},
		{"task-list", "task-list"},
		{"Inspect this.\nTOKEN=sample-value", "Inspect this.\nTOKEN=[redacted]"},
		{"GITHUB_TOKEN='two words' git status", "GITHUB_TOKEN='[redacted]' git status"},
		{"echo ghp_abcdef1234567890", "echo [redacted]"},
		{"https://user:password@example.org", "https://[redacted]@example.org"},
		{"Bearer first-part\nsecond-part", "[redacted]"},
		{`{"arguments":"{\"token\":\"secret value\"}"}`, "[redacted]"},
	} {
		preview, n, omitted := model.ReviewTracePayload(tt.input, 240)
		if preview != tt.want || n != len(tt.input) || omitted != 0 {
			t.Errorf("%q => %q, %d, %d", tt.input, preview, n, omitted)
		}
	}
	value := strings.Repeat("x", 239) + "界"
	preview, total, omitted := model.ReviewTracePayload(value, 240)
	if preview != value[:239] || total != 242 || omitted != 3 {
		t.Fatal(preview, total, omitted)
	}
}
