package mcp

import (
	"context"
	"sync"
	"time"
)

type requestTimeoutKey struct{}

// A logical tool call can exchange several wire requests. Each gets its own
// hard deadline and a renewable idle deadline while waiting for the server.
type requestTimeout struct {
	mu                   sync.Mutex
	idle, hard           time.Duration
	cancel               context.CancelCauseFunc
	idleTimer, hardTimer *time.Timer
	pauses               int
}

func (t *requestTimeout) arm(slot **time.Timer, duration time.Duration) {
	if *slot != nil {
		(*slot).Stop()
	}
	// A stopped callback may already be waiting for the lock.
	var timer *time.Timer
	timer = time.AfterFunc(duration, func() {
		t.mu.Lock()
		defer t.mu.Unlock()
		if *slot == timer {
			t.cancel(ErrOperationTimeout)
		}
	})
	*slot = timer
}

func (t *requestTimeout) start() {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.arm(&t.hardTimer, t.hard)
	t.arm(&t.idleTimer, t.idle)
}

func (t *requestTimeout) finish() {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.hardTimer.Stop()
	if t.idleTimer != nil {
		t.idleTimer.Stop()
	}
	t.hardTimer, t.idleTimer = nil, nil
	t.pauses = 0
}

func (t *requestTimeout) progress() {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.idleTimer != nil {
		t.arm(&t.idleTimer, t.idle)
	}
}

func (t *requestTimeout) pause() func() {
	t.mu.Lock()
	defer t.mu.Unlock()
	request := t.hardTimer
	if request == nil {
		return func() {}
	}
	if t.idleTimer != nil {
		t.idleTimer.Stop()
		t.idleTimer = nil
	}
	t.pauses++
	return func() {
		t.mu.Lock()
		defer t.mu.Unlock()
		if t.hardTimer == request {
			t.pauses--
			if t.pauses == 0 {
				t.arm(&t.idleTimer, t.idle)
			}
		}
	}
}
