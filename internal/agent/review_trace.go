package agent

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"sync"
	"time"

	"gx/internal/permissions"
)

type ReviewAttempt struct {
	Result     string `json:"result"`
	ElapsedMS  int64  `json:"elapsed_ms"`
	Error      string `json:"error,omitempty"`
	HTTPStatus int    `json:"http_status,omitempty"`
}

type ReviewTrace struct {
	At              time.Time       `json:"at"`
	AtMS            int64           `json:"at_ms"`
	Reused          bool            `json:"reused"`
	Outcome         string          `json:"outcome"`
	Tool            string          `json:"tool"`
	CallID          string          `json:"call_id"`
	Origin          string          `json:"origin"`
	ElapsedMS       *int64          `json:"elapsed_ms,omitempty"`
	Attempts        []ReviewAttempt `json:"attempts,omitempty"`
	AttemptsOmitted int             `json:"attempts_omitted,omitempty"`
}

func (r *ReviewTrace) sent(start time.Time, err error) *ReviewAttempt {
	a := ReviewAttempt{ElapsedMS: time.Since(start).Milliseconds(), Result: "answered"}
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
	for a.parentAgent != nil {
		a = a.parentAgent
	}
	return &a.reviewTraces
}

func retainReview(rows []ReviewTrace, capacity int, row ReviewTrace) []ReviewTrace {
	if len(rows) == capacity {
		copy(rows, rows[1:])
		rows = rows[:capacity-1]
	}
	return append(rows, row)
}

func (h *reviewTraceHistory) finish(r ReviewTrace, allow bool, err error) {
	elapsed := time.Since(r.At).Milliseconds()
	r.ElapsedMS = &elapsed
	switch {
	case errors.Is(err, permissions.ErrIncompleteReview):
		r.Outcome = "held"
	case errors.Is(err, context.Canceled):
		r.Outcome = "error"
	case err != nil:
		r.Outcome = "unavailable"
	case allow:
		r.Outcome = "clear"
	default:
		r.Outcome = "caution"
	}
	h.add(r)
}

type ReviewCounts struct {
	Reviews  int            `json:"reviews"`
	Reused   int            `json:"reused"`
	Outcomes map[string]int `json:"outcomes"`
}

func (a *Agent) recordReusedReview(callID, tool, result string) {
	var hold struct{ Error struct{ Reason string } }
	if json.Unmarshal([]byte(result), &hold) != nil {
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
	origin := "root"
	if a.parentAgent != nil {
		origin = "subagent"
	}
	a.reviewHistoryStore().add(ReviewTrace{At: time.Now(), CallID: callID, Tool: tool, Origin: origin, Reused: true, Outcome: outcome})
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
