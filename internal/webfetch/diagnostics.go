package webfetch

import (
	"errors"
	"slices"
	"sync"
	"time"
)

// NetworkCall records transport metadata only. The URL, arguments and response
// are deliberately absent, including for requests involving signed URLs.
type NetworkCall struct {
	Source        string    `json:"source"`
	At            time.Time `json:"at"`
	AtMS          int64     `json:"at_ms"`
	DurationMS    int64     `json:"duration_ms"`
	Status        int       `json:"status,omitempty"`
	ResponseBytes int       `json:"response_bytes"`
	Error         string    `json:"error,omitempty"`
}

func (c NetworkCall) Failed() bool { return c.Error != "" || c.Status >= 400 }

type NetworkTotals struct {
	Calls   uint64 `json:"calls"`
	OK      uint64 `json:"ok"`
	Errors  uint64 `json:"errors"`
	TotalMS int64  `json:"total_ms"`
}

type networkHistory struct {
	mu             sync.Mutex
	recent, failed []NetworkCall
	totals         NetworkTotals
}

var targetHistory networkHistory

func keepCall(rows []NetworkCall, c NetworkCall) []NetworkCall {
	const capacity = 32
	if len(rows) == capacity {
		copy(rows, rows[1:])
		rows[capacity-1] = c
		return rows
	}
	return append(rows, c)
}

func (h *networkHistory) record(start time.Time, resp *Response, err error, subagent bool) {
	call := NetworkCall{At: start.UTC().Truncate(time.Millisecond), AtMS: start.UnixMilli(), DurationMS: time.Since(start).Milliseconds()}
	call.Source = "parent"
	if subagent {
		call.Source = "subagent"
	}
	if resp != nil {
		call.Status = resp.Status
		call.ResponseBytes = len(resp.Body)
	} else if err != nil {
		var encoding *encodingError
		var redirect *Redirect
		switch {
		case errors.As(err, &encoding):
			call.Status = encoding.status
		case errors.As(err, &redirect): // A cross-host redirect ends this retrieval normally.
		default:
			call.Error = transportErrorName(err)
		}
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.totals.Calls++
	h.totals.TotalMS += call.DurationMS
	h.recent = keepCall(h.recent, call)
	if call.Failed() {
		h.totals.Errors++
		h.failed = keepCall(h.failed, call)
	} else {
		h.totals.OK++
	}
}

func NetworkDiagnostics() (NetworkTotals, []NetworkCall, []NetworkCall) {
	return targetHistory.snapshot()
}

func (h *networkHistory) snapshot() (NetworkTotals, []NetworkCall, []NetworkCall) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.totals, slices.Clone(h.recent), slices.Clone(h.failed)
}
