package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"unicode/utf8"
)

type progressNote struct {
	value   float64
	total   *float64
	message *string
}

func (n progressNote) text() string {
	if n.message != nil {
		return *n.message
	}
	text := fmt.Sprintf("MCP progress %.2f", n.value)
	if n.total != nil {
		text += fmt.Sprintf("/%.2f", *n.total)
	}
	if len(text) > 96 {
		return "MCP progress"
	}
	return text
}

type progressContextKey struct{}

// WithProgress delivers accepted progress for tools called with this context.
func WithProgress(ctx context.Context, report func(string)) context.Context {
	return context.WithValue(ctx, progressContextKey{}, func(n progressNote) { report(n.text()) })
}

// A slow display must not stall the connection reader or another tool.
// Retain the latest increasing value until the display can accept it.
type progressWatch struct {
	mu           sync.Mutex
	last         float64
	seen, closed bool
	clock        *requestTimeout
	notes        chan progressNote
	done         chan struct{}
}

func (w *progressWatch) seal() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if !w.closed {
		w.closed = true
		if w.clock != nil {
			w.clock.finish()
		}
		if w.notes != nil {
			close(w.notes)
		}
	}
}

func (c *rpcClient) watchProgress(id int, report func(progressNote)) func() {
	return c.registerProgress(id, report, nil)
}

func (c *rpcClient) registerProgress(id int, report func(progressNote), clock *requestTimeout) func() {
	if report == nil && clock == nil {
		return func() {}
	}
	w := &progressWatch{clock: clock}
	if report != nil {
		w.notes = make(chan progressNote, 1)
		w.done = make(chan struct{})
		go func() {
			defer close(w.done)
			for n := range w.notes {
				report(n)
			}
		}()
	}
	if clock != nil {
		clock.start()
	}
	c.progress.Store(id, w)
	return func() {
		c.progress.Delete(id)
		w.seal()
		if w.done != nil {
			<-w.done
		}
	}
}

func (c *rpcClient) watchTool(ctx context.Context, req map[string]any) func() {
	report, _ := ctx.Value(progressContextKey{}).(func(progressNote))
	clock, _ := ctx.Value(requestTimeoutKey{}).(*requestTimeout)
	return c.registerProgress(req["id"].(int), report, clock)
}

func (c *rpcClient) receiveProgress(params json.RawMessage) {
	fields, err := object(params)
	if err != nil {
		return
	}
	var token int
	var value *float64
	if json.Unmarshal(fields["progressToken"], &token) != nil || token <= 0 ||
		json.Unmarshal(fields["progress"], &value) != nil || value == nil {
		return
	}
	c.acceptRequestProgress(token, *value)
	v, ok := c.progress.Load(token)
	if !ok {
		return
	}
	w := v.(*progressWatch)
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed || w.seen && *value <= w.last {
		return
	}
	w.seen, w.last = true, *value
	if w.clock != nil {
		w.clock.progress()
	}
	if w.notes == nil {
		return
	}
	n := progressNote{value: *value}
	if json.Unmarshal(fields["total"], &n.total) != nil {
		n.total = nil
	}
	var message *string
	raw := fields["message"]
	if json.Unmarshal(raw, &message) == nil && message != nil && (len(*message) <= 1024 || bytes.IndexByte(raw, '\\') < 0) {
		s := *message
		suffix := ""
		if len(s) > 160 {
			end := 160
			for !utf8.RuneStart(s[end]) {
				end--
			}
			s = s[:end]
			suffix = "..."
		}
		s = strings.Map(func(r rune) rune {
			if r < 32 || r == 127 {
				return '?'
			}
			return r
		}, s) + suffix
		n.message = &s
	}
	select {
	case <-w.notes:
	default:
	}
	w.notes <- n
}
