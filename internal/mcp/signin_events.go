package mcp

import (
	"errors"
	"strings"
	"sync"
	"time"
)

const SignInHistoryCapacity = 32

type SignInEvent struct {
	Server   string    `json:"server"`
	Kind     string    `json:"kind"`
	Reason   string    `json:"reason"`
	Sequence uint64    `json:"sequence"`
	At       time.Time `json:"at"`
	AtMS     int64     `json:"at_ms"`
}

type signInHistory struct {
	mu     sync.Mutex
	total  uint64
	events [SignInHistoryCapacity]SignInEvent
}

// A reload replaces a runtime. Its completed sign-ins still belong to the process.
var signIns signInHistory

func (h *signInHistory) record(server, kind, reason string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	at := time.Now().UTC().Truncate(time.Millisecond)
	index := h.total % SignInHistoryCapacity
	h.total++
	h.events[index] = SignInEvent{Server: strings.Clone(utf8Prefix(server, 64)), Kind: kind, Reason: reason, Sequence: h.total, At: at, AtMS: at.UnixMilli()}
}

func (h *signInHistory) snapshot() ([]SignInEvent, uint64) {
	h.mu.Lock()
	defer h.mu.Unlock()
	n := min(h.total, SignInHistoryCapacity)
	dropped := h.total - n
	events := make([]SignInEvent, n)
	for i := range events {
		events[i] = h.events[(dropped+uint64(i))%SignInHistoryCapacity]
	}
	return events, dropped
}

func SignInEvents() ([]SignInEvent, uint64) { return signIns.snapshot() }

type loginChallenge struct {
	key    inventoryKey
	err    error
	reason string
}

// A repeatedly inspected server has one outstanding challenge. A successful
// connection clears it so a subsequent rejection becomes a new event.
func (r *Runtime) observeLogin(s *Server, err error) {
	if s.Transport != "http" || s.Source == "acp" {
		return
	}
	if err == nil {
		delete(r.challenges, s.Name)
		return
	}
	if !needsHTTPLogin(err) {
		return
	}
	reason := "no_login"
	var refused loginRefusal
	switch {
	case errors.As(err, &refused):
		reason = "login_refused"
	case errors.Is(err, errRefreshRefused):
		reason = "refresh_refused"
	case errors.Is(err, errMoreScopes):
		reason = "more_scopes"
	}
	key := inventoryKey{s.identity, s.Source, s.File, s.Status}
	last := r.challenges[s.Name]
	if r.challenges == nil {
		r.challenges = make(map[string]loginChallenge)
	}
	r.challenges[s.Name] = loginChallenge{key, err, reason}
	if last.key != key || last.reason != reason {
		signIns.record(s.Name, "needs_login", reason)
	}
}
