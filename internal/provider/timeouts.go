package provider

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptrace"
	"sync"
	"time"
)

func timeoutDuration(ms uint32, fallback time.Duration) time.Duration {
	if ms == 0 {
		return fallback
	}
	return time.Duration(ms) * time.Millisecond
}

const firstResponsePhase = "waiting for response headers (timeouts.first_response_ms)"

type phaseTimeout struct {
	connection, phase string
	bound             time.Duration
}

func (e *phaseTimeout) Error() string {
	return fmt.Sprintf("provider %s timed out after %d ms %s", e.connection, e.bound.Milliseconds(), e.phase)
}
func (e *phaseTimeout) Unwrap() error { return context.DeadlineExceeded }

// One request owns its timer. State transitions and a racing timer callback
// both check the current absolute deadline under the same lock.
type connectionWatch struct {
	mu                sync.Mutex
	ctx               context.Context
	cancel            context.CancelCauseFunc
	timer             *time.Timer
	until             time.Time
	connection, phase string
	bound             time.Duration
	stall             time.Duration
	done              bool
}

func (w *connectionWatch) expireLocked() {
	if !w.done && !w.until.IsZero() && !time.Now().Before(w.until) {
		w.done = true
		w.cancel(&phaseTimeout{w.connection, w.phase, w.bound})
	}
}

func (w *connectionWatch) arm(phase string, d time.Duration) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.expireLocked()
	if w.done || w.ctx.Err() != nil {
		return
	}
	w.phase, w.bound = phase, d
	if w.timer != nil {
		w.timer.Stop()
	}
	w.until = time.Time{}
	if d <= 0 {
		return
	}
	w.until = time.Now().Add(d)
	if w.timer == nil {
		w.timer = time.AfterFunc(d, func() { w.mu.Lock(); defer w.mu.Unlock(); w.expireLocked() })
	} else {
		w.timer.Reset(d)
	}
}

func (w *connectionWatch) finish() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.expireLocked()
	w.done = true
	if w.timer != nil {
		w.timer.Stop()
	}
	return context.Cause(w.ctx)
}

type watchedBody struct {
	io.ReadCloser
	watch *connectionWatch
}

func (b *watchedBody) eventReceived() {
	b.watch.arm("stream stalled (timeouts.stall_ms)", b.watch.stall)
}
func (b *watchedBody) Close() error {
	b.watch.finish()
	b.watch.cancel(context.Canceled)
	return b.ReadCloser.Close()
}

func (c *Client) send(req *http.Request) (*http.Response, error) {
	client := c.httpClient()
	if c.Connection == nil || req.Method != http.MethodPost {
		return client.Do(req)
	}
	limits := c.Connection.Timeouts
	ctx, cancel := context.WithCancelCause(req.Context())
	w := &connectionWatch{ctx: ctx, cancel: cancel, connection: c.Connection.Name}
	if _, bounded := ctx.Deadline(); !bounded || limits.StallMS != 0 {
		w.stall = timeoutDuration(limits.StallMS, 10*time.Minute)
	}
	head := func() {
		w.arm(firstResponsePhase, timeoutDuration(limits.FirstResponseMS, 2*time.Minute))
	}
	transport := client.Transport
	if transport == nil {
		transport = http.DefaultTransport
		if standard, ok := transport.(*http.Transport); ok {
			c.configuredTransportOnce.Do(func() {
				t := standard.Clone()
				bound := timeoutDuration(limits.ConnectMS, 30*time.Second)
				dialer := net.Dialer{Timeout: bound, KeepAlive: 30 * time.Second}
				t.DialContext = dialer.DialContext
				t.TLSHandshakeTimeout = bound
				c.configuredTransport = t
			})
			client.Transport = c.configuredTransport
		}
	}
	switch transport.(type) {
	case *http.Transport:
		w.arm("connecting (timeouts.connect_ms)", timeoutDuration(limits.ConnectMS, 30*time.Second))
		ctx = httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{GotConn: func(httptrace.GotConnInfo) { head() }})
	default:
		// A custom RoundTripper need not report socket acquisition.
		head()
	}
	resp, err := client.Do(req.WithContext(ctx))
	if err != nil {
		cause := w.finish()
		cancel(context.Canceled)
		if cause != nil {
			return nil, cause
		}
		return nil, err
	}
	if resp.StatusCode == http.StatusOK {
		w.arm("stream stalled (timeouts.stall_ms)", w.stall)
	} else {
		w.arm("reading error response", 30*time.Second)
	}
	resp.Body = &watchedBody{resp.Body, w}
	return resp, nil
}

// Finish the timing window before local accounting and preserve its cause even
// when the stream decoder translates a transport error into a protocol error.
func finishResponse(body io.ReadCloser) error {
	if traced, ok := body.(*tracedBody); ok {
		body = traced.ReadCloser
	}
	if b, ok := body.(*watchedBody); ok {
		return b.watch.finish()
	}
	return nil
}
