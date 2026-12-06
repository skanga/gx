package agent

import (
	"context"
	"slices"
	"sync"
	"time"

	"gx/internal/hooks"
)

// SessionEndHooks owns detached hooks for one terminal, ask command, or ACP server.
// Its owner serializes End and Close when switching sessions or shutting down.
type SessionEndHooks struct {
	ctx      context.Context
	cancel   context.CancelFunc
	slots    chan struct{}
	workers  sync.WaitGroup
	deadline time.Time
}

func (h *SessionEndHooks) End(a *Agent, reason string) {
	id := a.Session.ID()
	a.sessionStartMu.Lock()
	entry, started := a.sessionStarts[id]
	delete(a.sessionStarts, id)
	delete(a.heldHookNotices, id)
	a.sessionStartMu.Unlock()
	a.instructionMu.Lock()
	a.instructionDecisions = slices.DeleteFunc(a.instructionDecisions, func(d instructionDecision) bool { return d.session == id })
	a.instructionMu.Unlock()
	if !started || entry.surface == "subagent" {
		return
	}
	run := func(ctx context.Context) {
		_, _ = hooks.Dispatch(ctx, entry.profile, entry.cwd, hooks.Event{Name: "SessionEnd", Match: reason, Surface: entry.surface, SessionID: id, Mode: entry.mode, Fields: map[string]any{"reason": reason}}, false)
	}
	if reason == "exit" {
		if h.deadline.IsZero() {
			h.deadline = time.Now().Add(1500 * time.Millisecond)
		}
		ctx, cancel := context.WithDeadline(context.Background(), h.deadline)
		defer cancel()
		run(ctx)
		return
	}
	if h.ctx == nil {
		h.ctx, h.cancel = context.WithCancel(context.Background())
		h.slots = make(chan struct{}, 8)
	}
	select {
	case h.slots <- struct{}{}:
		h.workers.Add(1)
		go func() {
			defer h.workers.Done()
			defer func() { <-h.slots }()
			run(h.ctx)
		}()
	default:
	}
}

func (h *SessionEndHooks) Close() {
	if h.cancel != nil {
		h.cancel()
		h.workers.Wait()
	}
}
