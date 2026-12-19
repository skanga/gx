package netdiag

import (
	"context"
	"slices"
	"sort"
	"sync"
	"time"
)

// NetworkCall stores transport metadata and a bounded, redacted model error.
// Request URLs, arguments and raw responses stay out of the history.
type NetworkCall struct {
	TurnID             uint64 `json:"turn_id,omitempty"`
	StepID             uint64 `json:"step_id,omitempty"`
	Kind               string `json:"kind"`
	Model              string `json:"model"`
	Provider           string `json:"provider,omitempty"`
	StopReason         string `json:"stop_reason,omitempty"`
	ProviderStopReason string `json:"provider_stop_reason,omitempty"`
	GenerationID       string `json:"generation_id,omitempty"`
	ServedBy           string `json:"served_by,omitempty"`
	Effort             string `json:"effort,omitempty"`
	FirstOutputMS      *int64 `json:"first_output_ms,omitempty"`
	InputTokens        int64  `json:"input_tokens"`
	OutputTokens       int64  `json:"output_tokens"`
	CacheRead          *int64 `json:"cache_read_tokens,omitempty"`
	CacheWrite         *int64 `json:"cache_write_tokens,omitempty"`

	Source        string    `json:"source"`
	At            time.Time `json:"at"`
	AtMS          int64     `json:"at_ms"`
	DurationMS    int64     `json:"duration_ms"`
	Status        int       `json:"status,omitempty"`
	ResponseBytes int       `json:"response_bytes"`
	Error         string    `json:"error,omitempty"`
	GatewaySchema string    `json:"gateway_schema,omitempty"`
	RequestShape  string    `json:"request_shape,omitempty"`
	GatewayError  string    `json:"gateway_error,omitempty"`
}

func (c NetworkCall) Failed() bool { return c.Error != "" || c.Status >= 400 }

type NetworkTotals struct {
	Calls   uint64 `json:"calls"`
	OK      uint64 `json:"ok"`
	Errors  uint64 `json:"errors"`
	TotalMS int64  `json:"total_ms"`
}

type OSError struct {
	At    time.Time `json:"at"`
	AtMS  int64     `json:"at_ms"`
	Call  string    `json:"call"`
	Errno int       `json:"errno,omitempty"`
	Name  string    `json:"errno_name,omitempty"`
}

type History struct {
	osErrors       []OSError
	osErrorCount   uint64
	mu             sync.Mutex
	recent, failed []NetworkCall
	totals         NetworkTotals
	turns          []Turn
	evicted        uint64
}

var Process History

func (h *History) RecordOSError(note OSError) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.osErrorCount++
	const capacity = 16
	if len(h.osErrors) == capacity {
		copy(h.osErrors, h.osErrors[1:])
		h.osErrors = h.osErrors[:capacity-1]
	}
	h.osErrors = append(h.osErrors, note)
}

func keepCall(rows []NetworkCall, c NetworkCall) []NetworkCall {
	const capacity = 32
	if len(rows) == capacity {
		copy(rows, rows[1:])
		rows[capacity-1] = c
		return rows
	}
	return append(rows, c)
}

type positionKey struct{}
type position struct {
	turn, step uint64
	child      bool
}

func WithPosition(ctx context.Context, turn, step uint64, child bool) context.Context {
	return context.WithValue(ctx, positionKey{}, position{turn, step, child})
}

// TurnID returns the current turn number, or zero outside a turn.
func TurnID(ctx context.Context) uint64 {
	pos, _ := ctx.Value(positionKey{}).(position)
	return pos.turn
}

func NewCall(ctx context.Context, start time.Time, kind string, child bool) NetworkCall {
	pos, _ := ctx.Value(positionKey{}).(position)
	source := "parent"
	if child || pos.child {
		source = "subagent"
	}
	return NetworkCall{Kind: kind, Source: source, TurnID: pos.turn, StepID: pos.step, At: start.UTC().Truncate(time.Millisecond), AtMS: start.UnixMilli()}
}

type Turn struct {
	ID             uint64    `json:"turn_id"`
	Calls          uint64    `json:"calls"`
	Errors         uint64    `json:"errors"`
	SubagentCalls  uint64    `json:"subagent_calls"`
	TotalMS        int64     `json:"total_ms"`
	FirstStarted   time.Time `json:"first_started_at"`
	FirstStartedMS int64     `json:"first_started_at_ms,omitempty"`
}

func (h *History) recordTurn(c NetworkCall) {
	if c.TurnID == 0 {
		return
	}
	index := sort.Search(len(h.turns), func(i int) bool { return h.turns[i].ID >= c.TurnID })
	if index == len(h.turns) || h.turns[index].ID != c.TurnID {
		if len(h.turns) == 16 {
			h.turns = h.turns[1:]
			index = max(0, index-1)
			h.evicted++
		}
		h.turns = slices.Insert(h.turns, index, Turn{ID: c.TurnID, FirstStarted: c.At, FirstStartedMS: c.AtMS})
	}
	t := &h.turns[index]
	t.Calls++
	if c.Failed() {
		t.Errors++
	}
	if c.Source == "subagent" {
		t.SubagentCalls++
	}
	t.TotalMS += c.DurationMS
	if c.At.Before(t.FirstStarted) {
		t.FirstStarted, t.FirstStartedMS = c.At, c.AtMS
	}
}

func (h *History) Record(call NetworkCall) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.recordTurn(call)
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

type Snapshot struct {
	OSErrors       []OSError
	OSErrorCount   uint64
	Totals         NetworkTotals
	Recent, Failed []NetworkCall
	Turns          []Turn
	Evicted        uint64
}

func (h *History) Snapshot() Snapshot {
	h.mu.Lock()
	defer h.mu.Unlock()
	return Snapshot{OSErrors: slices.Clone(h.osErrors), OSErrorCount: h.osErrorCount, Totals: h.totals, Recent: slices.Clone(h.recent), Failed: slices.Clone(h.failed), Turns: slices.Clone(h.turns), Evicted: h.evicted}
}
