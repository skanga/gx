package provider

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptrace"
	"sync"
	"syscall"
	"time"

	"gx/internal/debugtrace"
)

// HTTP callbacks may run on the transport's reader and writer goroutines.
type gatewayConnection struct {
	opens            int
	reused, received bool
	sent             time.Time
}

func (g gatewayConnection) stale(err error, now time.Time) bool {
	if g.opens != 1 || !g.reused || g.received || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	reset := errors.Is(err, syscall.ECONNRESET) || errors.Is(err, syscall.ENOTCONN)
	if g.sent.IsZero() {
		return reset
	}
	return now.Sub(g.sent) <= 5*time.Second && (reset || errors.Is(err, io.EOF))
}

// The transport can retry a write that sent no bytes on its own. Count
// actual connection acquisitions so that also consumes the one silent retry.
func (c *Client) sendGateway(req *http.Request, row *modelTrace) (*http.Response, error) {
	client := c.httpClient()
	ctx := req.Context()
	trace := debugtrace.OpenContext(ctx, "")
	defer trace.Close()
	var turn, step uint64
	if row != nil {
		turn, step = row.call.TurnID, row.call.StepID
	}
	for attempt := 1; ; attempt++ {
		var mu sync.Mutex
		var state gatewayConnection
		hooks := &httptrace.ClientTrace{
			GotConn: func(info httptrace.GotConnInfo) {
				mu.Lock()
				if state.opens > 0 {
					trace.Line("gateway", "event=stale_connection_retry turn_id=%d step_id=%d attempt=%d stage=send", turn, step, attempt+state.opens-1)
				}
				trace.Line("gateway", "event=after_request_open turn_id=%d step_id=%d attempt=%d", turn, step, attempt+state.opens)
				state.opens++
				state.reused = info.Reused
				mu.Unlock()
			},
			WroteRequest: func(info httptrace.WroteRequestInfo) {
				if info.Err == nil {
					mu.Lock()
					state.sent = time.Now()
					mu.Unlock()
				}
			},
			GotFirstResponseByte: func() { mu.Lock(); state.received = true; mu.Unlock() },
		}
		resp, err := client.Do(req.WithContext(httptrace.WithClientTrace(ctx, hooks)))
		mu.Lock()
		observed := state
		mu.Unlock()
		if row != nil {
			row.gatewayAttempt = attempt + max(0, observed.opens-1)
		}
		if err == nil || ctx.Err() != nil || !observed.reused {
			return resp, err
		}
		stage := "send"
		if !observed.sent.IsZero() {
			stage = "head"
		}
		retry := attempt == 1 && req.GetBody != nil && observed.stale(err, time.Now())
		event := "reused_connection_failure"
		if retry {
			event = "stale_connection_retry"
		}
		trace.Line("gateway", "event=%s turn_id=%d step_id=%d attempt=%d stage=%s saw_response=%t", event, turn, step, attempt+observed.opens-1, stage, observed.received)
		if !retry {
			return resp, err
		}
		body, openErr := req.GetBody()
		if openErr != nil {
			return nil, err
		}
		req = req.Clone(ctx)
		req.Body = body
		// Isolate the fresh dial from unrelated origins in the shared pool.
		transport := client.Transport
		if transport == nil {
			transport = http.DefaultTransport
		}
		if base, ok := transport.(*http.Transport); ok {
			fresh := base.Clone()
			fresh.DisableKeepAlives = true
			client.Transport = fresh
		}
	}
}
