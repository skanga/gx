package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"gx/internal/model"
	"gx/internal/permissions"
	"gx/internal/workspace"
)

type ReviewAttempt struct {
	Result     string `json:"result"`
	ElapsedMS  int64  `json:"elapsed_ms"`
	Error      string `json:"error,omitempty"`
	HTTPStatus int    `json:"http_status,omitempty"`
}

type ReviewTrace struct {
	At               time.Time       `json:"at"`
	AtMS             int64           `json:"at_ms"`
	Reused           bool            `json:"reused"`
	Risk             string          `json:"risk,omitempty"`
	Reason           string          `json:"reason,omitempty"`
	ActionKind       string          `json:"action_kind,omitempty"`
	Action           string          `json:"action,omitempty"`
	ActionBytes      int             `json:"action_bytes,omitempty"`
	ActionOmitted    int             `json:"action_omitted_bytes,omitempty"`
	Rationale        string          `json:"rationale,omitempty"`
	RationaleBytes   int             `json:"rationale_bytes,omitempty"`
	RationaleOmitted int             `json:"rationale_omitted_bytes,omitempty"`
	Outcome          string          `json:"outcome"`
	Tool             string          `json:"tool"`
	CallID           string          `json:"call_id"`
	Origin           string          `json:"origin"`
	ElapsedMS        *int64          `json:"elapsed_ms,omitempty"`
	Attempts         []ReviewAttempt `json:"attempts,omitempty"`
	AttemptsOmitted  int             `json:"attempts_omitted,omitempty"`
}

func (r *ReviewTrace) setAction(kind, value string) {
	r.ActionKind = kind
	r.Action, r.ActionBytes, r.ActionOmitted = model.ReviewTracePayload(value, 240)
}

func (r *ReviewTrace) setRationale(value string) {
	r.Rationale, r.RationaleBytes, r.RationaleOmitted = model.ReviewTracePayload(value, 1024)
}

func (r *ReviewTrace) sent(elapsed time.Duration, err error) *ReviewAttempt {
	a := ReviewAttempt{ElapsedMS: elapsed.Milliseconds(), Result: "answered"}
	var status interface{ HTTPStatus() int }
	if errors.As(err, &status) {
		a.HTTPStatus = status.HTTPStatus()
	}
	temporary := reviewTransportFailure(err)
	switch {
	case err == nil:
	case errors.Is(err, context.Canceled):
		a.Result = "cancelled"
	case errors.Is(err, context.DeadlineExceeded):
		a.Result, a.Error = "timed_out", "Timeout"
	case temporary != nil:
		a.Result = "transient_failure"
		if a.HTTPStatus == 0 {
			a.Error = temporary.Cause
		}
	case a.HTTPStatus != 0:
		a.Result = "permanent_failure"
	default:
		a.Result = "call_failed"
	}
	if len(r.Attempts) < 16 {
		r.Attempts = append(r.Attempts, a)
	} else {
		r.Attempts[15] = a
		r.AttemptsOmitted++
	}
	return &r.Attempts[len(r.Attempts)-1]
}

type reviewTraceHistory struct {
	mu           sync.Mutex
	recent, held []ReviewTrace
	counts       ReviewCounts
}

func (a *Agent) reviewHistoryStore() *reviewTraceHistory {
	return &a.rootAgent().reviewTraces
}

func retainReview(rows []ReviewTrace, capacity int, row ReviewTrace) []ReviewTrace {
	if len(rows) == capacity {
		copy(rows, rows[1:])
		rows = rows[:capacity-1]
	}
	return append(rows, row)
}

func (h *reviewTraceHistory) finish(r ReviewTrace, allow bool, err error) error {
	elapsed := time.Since(r.At).Milliseconds()
	r.ElapsedMS = &elapsed
	var ended *workspace.ShellInputEnded
	switch {
	case errors.As(err, &ended):
		r.Outcome, r.Reason = "error", "ShellInputSessionEnded"
	case errors.Is(err, permissions.ErrIncompleteReview):
		r.Outcome, r.Reason = "held", "review_evidence_incomplete"
	case errors.Is(err, context.Canceled):
		r.Outcome, r.Reason = "error", "Cancelled"
	case err != nil:
		r.Outcome = "unavailable"
		failure := permissions.DescribeReviewFailure(err)
		failure.Attempts = len(r.Attempts) + r.AttemptsOmitted
		if n := len(r.Attempts); n > 0 && !errors.Is(err, permissions.ErrReviewConstructionTimeout) {
			last := r.Attempts[n-1]
			switch last.Result {
			case "transient_failure":
				failure.Reason = "transport_transient"
			case "permanent_failure":
				failure.Reason = "transport_permanent"
			}
			failure.Detail = last.Error
			if last.HTTPStatus != 0 {
				failure.Detail = fmt.Sprintf("HTTP %d", last.HTTPStatus)
			}
		}
		r.Reason = failure.Reason
		err = &failure
	case allow:
		r.Outcome, r.Risk = "clear", "low"
	default:
		r.Outcome, r.Risk = "caution", "high"
	}
	h.add(r)
	return err
}

type ReviewCounts struct {
	Reviews  int            `json:"reviews"`
	Reused   int            `json:"reused"`
	Outcomes map[string]int `json:"outcomes"`
}

func (a *Agent) newReviewTrace(ctx context.Context, call model.Call) ReviewTrace {
	origin := "root"
	if _, delegated := ctx.Value(delegatedReviewKey{}).(reviewOrigin); delegated || a.parentAgent != nil {
		origin = "subagent"
	}
	return ReviewTrace{At: time.Now(), CallID: call.ID, Tool: call.Name, Origin: origin}
}

func (a *Agent) recordSkippedReview(ctx context.Context, call model.Call, reason string) {
	r := a.newReviewTrace(ctx, call)
	r.Outcome, r.Reason, r.ElapsedMS = "unavailable", reason, new(int64)
	r.setAction("", call.Arguments)
	a.reviewHistoryStore().add(r)
}

func (a *Agent) recordReusedReview(ctx context.Context, call model.Call, held permissions.HeldReview) {
	var hold struct {
		Error struct{ Reason string }
	}
	if json.Unmarshal([]byte(held.Result), &hold) != nil {
		return
	}
	outcome := "caution"
	switch hold.Error.Reason {
	case "review_evidence_incomplete":
		outcome = "held"
	case "review_caution":
	default:
		return
	}
	r := a.newReviewTrace(ctx, call)
	r.Reused, r.Outcome = true, outcome
	r.setAction("", call.Arguments)
	if outcome == "held" {
		r.Reason = hold.Error.Reason
	} else {
		r.Risk = "high"
		r.Rationale, r.RationaleBytes, r.RationaleOmitted = held.Rationale, held.RationaleBytes, held.RationaleOmitted
	}
	a.reviewHistoryStore().add(r)
}

func (h *reviewTraceHistory) add(r ReviewTrace) {
	r.At = r.At.UTC()
	r.AtMS = r.At.UnixMilli()
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.counts.Outcomes == nil {
		h.counts.Outcomes = make(map[string]int)
	}
	if r.Reused {
		h.counts.Reused++
	} else {
		h.counts.Reviews++
		h.counts.Outcomes[r.Outcome]++
	}
	h.recent = retainReview(h.recent, 64, r)
	if r.Outcome != "clear" {
		h.held = retainReview(h.held, 32, r)
	}
}

func (a *Agent) ReviewTraces() (counts ReviewCounts, recent, held []ReviewTrace) {
	h := a.reviewHistoryStore()
	h.mu.Lock()
	defer h.mu.Unlock()
	counts = h.counts
	counts.Outcomes = make(map[string]int, 5)
	for _, k := range []string{"clear", "held", "caution", "unavailable", "error"} {
		counts.Outcomes[k] = h.counts.Outcomes[k]
	}
	return counts, slices.Clone(h.recent), slices.Clone(h.held)
}
