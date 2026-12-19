package agent

import (
	"context"
	"slices"
	"sync"
	"time"

	"gx/internal/hooks"
	"gx/internal/profile"
)

// SessionHooks owns detached hooks for one terminal, ask command, or ACP server.
// Its owner serializes End and Close when switching sessions or shutting down.
type SessionHooks struct {
	mu       sync.Mutex
	closed   bool
	ctx      context.Context
	cancel   context.CancelFunc
	slots    chan struct{}
	workers  sync.WaitGroup
	deadline time.Time
}

func (h *SessionHooks) End(a *Agent, reason string) {
	id := a.Session.ID()
	a.sessionStartMu.Lock()
	entry, started := a.sessionStarts[id]
	delete(a.sessionStarts, id)
	delete(a.modelSwitchNotes, id)
	delete(a.heldHookNotices, id)
	a.sessionStartMu.Unlock()
	a.instructionMu.Lock()
	a.instructionDecisions = slices.DeleteFunc(a.instructionDecisions, func(d instructionDecision) bool { return d.session == id })
	a.instructionMu.Unlock()
	if !started || entry.surface == "subagent" {
		return
	}
	ev := hooks.Event{Activation: a.HookActivation, Name: "SessionEnd", Match: reason, Surface: entry.surface, SessionID: id, Mode: entry.mode, Fields: map[string]any{"reason": reason}}
	if reason == "exit" {
		if h.deadline.IsZero() {
			h.deadline = time.Now().Add(1500 * time.Millisecond)
		}
		ctx, cancel := context.WithDeadline(context.Background(), h.deadline)
		defer cancel()
		_, _ = hooks.Dispatch(ctx, entry.profile, entry.cwd, ev, false)
		return
	}
	h.detach(entry.profile, entry.cwd, ev)
}

// Notification observes a prompt the user can answer. Its result must never
// affect the answer or become part of the model's conversation.
func (h *SessionHooks) Notification(a *Agent, kind, message string) {
	if a.Profile == "" {
		return
	}
	root, cwd := a.Profile, a.Workspace.LaunchDirectory
	ev := hooks.Event{Activation: a.HookActivation, Name: "Notification", Match: kind, Surface: a.HookSurface, SessionID: a.Session.ID(), Fields: map[string]any{"notification_type": kind, "message": message}}
	h.detach(root, cwd, ev)
}

func (h *SessionHooks) detach(root, cwd string, ev hooks.Event) {
	enabled, err := ev.Activation.Enabled(root, cwd)
	if err != nil || !enabled {
		return
	}
	list, err := ev.Activation.Load(root, cwd)
	if err != nil || list.Refused || !slices.ContainsFunc(list.Hooks, func(def profile.Hook) bool {
		return def.Event == ev.Name && def.Matches(ev.Match) && def.Status == "trusted"
	}) {
		return
	}

	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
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
			_, _ = hooks.Dispatch(h.ctx, root, cwd, ev, false)
		}()
	default:
	}
}

func (h *SessionHooks) Close() {
	h.mu.Lock()
	h.closed = true
	if h.cancel != nil {
		h.cancel()
	}
	h.mu.Unlock()
	h.workers.Wait()
}
