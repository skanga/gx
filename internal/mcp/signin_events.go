package mcp

import (
	"crypto/sha256"
	"errors"
	"fmt"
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
	key        inventoryKey
	err        error
	reason     string
	refusedNew time.Time
	tried      [sha256.Size]byte
}

func (c loginChallenge) newlySaved(grant savedGrant) bool {
	return grant.Access != "" && (!grant.expired() || grant.Refresh != "") && c.tried != sha256.Sum256([]byte(grant.Access))
}

func (c loginChallenge) announceRecovery(now time.Time) bool {
	return c.refusedNew.IsZero() || now.Sub(c.refusedNew) > 30*time.Second
}

// An inventory without an outstanding challenge stays passive. A changed
// credential on a challenged server must be checked against a fresh catalog.
func (r *Runtime) stillNeedsLogin(s *Server) bool {
	challenge, ok := r.challenges[s.Name]
	if !ok {
		return false
	}
	grant, _ := readGrant(r.ctx, r.storage, r.cwd, *s)
	if challenge.newlySaved(grant) {
		r.dropServer(s.Name)
		if r.starting[s.Name] != nil {
			r.discardStartup(s.Name)
		}
		_ = r.load(s)
	}
	_, ok = r.challenges[s.Name]
	return ok
}

// A repeatedly inspected server has one outstanding challenge. A successful
// connection clears it so a subsequent rejection becomes a new event.
func (r *Runtime) observeLogin(s *Server, err error) {
	if s.Transport != "http" || s.Source == "acp" {
		return
	}
	if err == nil {
		if challenge, ok := r.challenges[s.Name]; ok && challenge.announceRecovery(time.Now()) {
			grant, _ := readGrant(r.ctx, r.storage, r.cwd, *s)
			if challenge.newlySaved(grant) {
				signIns.record(s.Name, "signed_in", "none")
				if r.Notice != nil {
					r.Notice(fmt.Sprintf("Signed in to %s.", safeText(s.Name)))
				}
			}
		}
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
	next := loginChallenge{key: key, err: err, reason: reason, refusedNew: last.refusedNew}
	if reason == "login_refused" {
		next.tried = refused.accessHash
	} else if reason == "more_scopes" {
		grant, _ := readGrant(r.ctx, r.storage, r.cwd, *s)
		next.tried = sha256.Sum256([]byte(grant.Access))
	}
	r.challenges[s.Name] = next
	if last.key != key || last.reason != reason {
		signIns.record(s.Name, "needs_login", reason)
	}
}
