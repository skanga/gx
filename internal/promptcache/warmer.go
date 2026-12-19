// Package promptcache keeps a Gateway request alive between turns.
package promptcache

import (
	"context"
	"os"
	"strconv"
	"sync"
	"time"

	"gx/internal/debugtrace"
	"gx/internal/model"
)

// Warmer belongs to one open session. A generation binds a completed request
// to the selection that sent it, even if a model switch raced its response.
type Warmer struct {
	mu         sync.Mutex
	generation uint64
	closed     bool
	cancel     context.CancelFunc
	tasks      sync.WaitGroup
	usage      *model.Usage
}

type contextKey struct{}
type Scope struct {
	Cache  *Warmer
	Record func(*model.Usage) error
}

func WithSession(ctx context.Context, cache *Warmer, record func(*model.Usage) error) context.Context {
	return context.WithValue(ctx, contextKey{}, Scope{cache, record})
}
func From(ctx context.Context) Scope { scope, _ := ctx.Value(contextKey{}).(Scope); return scope }

func (w *Warmer) stopLocked() {
	w.generation++
	if w.cancel != nil {
		w.cancel()
		w.cancel = nil
	}
}
func (w *Warmer) Stop() { w.mu.Lock(); defer w.mu.Unlock(); w.stopLocked() }
func (w *Warmer) Begin() (uint64, *model.Usage) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.stopLocked()
	usage := w.usage
	w.usage = nil
	return w.generation, usage
}

func (w *Warmer) Close() {
	w.mu.Lock()
	w.closed = true
	w.stopLocked()
	w.mu.Unlock()
	w.tasks.Wait()
}

// Ping returns the time the successful request started, including a possible
// credential refresh, and the usage the provider reported.
type Ping func(context.Context, time.Time) (time.Time, *model.Usage, error)

func Trace(ctx context.Context, format string, args ...any) {
	t := debugtrace.OpenContext(ctx, "")
	defer t.Close()
	t.Line("cache_warming", format, args...)
}

func (w *Warmer) Arm(owner context.Context, generation uint64, started time.Time, name string, ping Ping) {
	ttl := 5 * time.Minute
	if ms, err := strconv.ParseInt(os.Getenv("GX_TEST_CACHE_WARMING_TTL_MS"), 10, 64); err == nil && ms >= 500 && ms <= ttl.Milliseconds() {
		ttl = time.Duration(ms) * time.Millisecond
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed || generation != w.generation || w.cancel != nil {
		return
	}
	ctx, cancel := context.WithCancel(context.WithoutCancel(owner))
	w.cancel = cancel
	w.tasks.Add(1)
	Trace(ctx, "event=armed model=%s generation=%d", name, generation)
	go func() {
		defer w.tasks.Done()
		defer func() {
			cancel()
			w.mu.Lock()
			if w.generation == generation {
				w.cancel = nil
			}
			w.mu.Unlock()
		}()
		interval := ttl - ttl/10
		limit := started.Add(6 * ttl)
		pings := 0
		for due := started.Add(interval); !due.After(limit); {
			latest := due.Add((ttl - interval) / 2)
			timer := time.NewTimer(time.Until(due))
			select {
			case <-ctx.Done():
				timer.Stop()
				return
			case <-timer.C:
			}
			if ctx.Err() != nil {
				return
			}
			if time.Now().After(latest) {
				Trace(ctx, "event=stopped reason=late pings=%d", pings)
				return
			}
			call, end := context.WithTimeout(ctx, time.Minute)
			pings++
			Trace(ctx, "event=ping model=%s generation=%d ping=%d", name, generation, pings)
			at, usage, err := ping(call, latest)
			end()
			if usage != nil {
				w.mu.Lock()
				if w.usage == nil {
					w.usage = &model.Usage{}
				}
				w.usage.Add(usage)
				w.mu.Unlock()
			}
			var read, write, output int64
			if usage != nil {
				if usage.CacheRead != nil {
					read = *usage.CacheRead
				}
				if usage.CacheWrite != nil {
					write = *usage.CacheWrite
				}
				if usage.Output != nil {
					output = *usage.Output
				}
			}
			outcome := "read"
			switch {
			case err != nil:
				outcome = "failed"
			case read <= 0 || write > read:
				outcome = "missed"
			}
			Trace(ctx, "event=ping_answered outcome=%s read=%d write=%d output=%d ms=%d err=%t", outcome, read, write, output, time.Since(at).Milliseconds(), err != nil)
			if ctx.Err() != nil {
				return
			}
			if outcome != "read" {
				Trace(ctx, "event=stopped reason=%s pings=%d", outcome, pings)
				return
			}
			due = at.Add(interval)
		}
		Trace(ctx, "event=stopped reason=cap pings=%d", pings)
	}()
}
