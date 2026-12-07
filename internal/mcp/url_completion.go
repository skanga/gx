package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"sync"
	"time"
)

var errURLsCompleted = errors.New("server confirmed browser completion")

// One stdio server can have several gx peers waiting for different URLs. Only
// a response to the registered call can arm its waiter, and only its IDs count.
type urlCompletions struct {
	mu    sync.Mutex
	calls map[string]*urlWait
}

type urlWait struct {
	ctx       context.Context
	cancel    context.CancelCauseFunc
	remaining int
	missing   map[string]bool
}

func (s *urlCompletions) watch(id int) (*urlWait, func()) {
	key := strconv.Itoa(id)
	ctx, cancel := context.WithCancelCause(context.Background())
	w := &urlWait{ctx: ctx, cancel: cancel}
	s.mu.Lock()
	if s.calls == nil {
		s.calls = make(map[string]*urlWait)
	}
	s.calls[key] = w
	s.mu.Unlock()
	return w, func() { s.mu.Lock(); delete(s.calls, key); cancel(nil); s.mu.Unlock() }
}

func (s *urlCompletions) observe(msg map[string]json.RawMessage) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.calls) == 0 || string(msg["jsonrpc"]) != `"2.0"` {
		return
	}
	if msg["method"] == nil {
		w := s.calls[string(msg["id"])]
		if w == nil || msg["error"] == nil || msg["result"] != nil || w.missing != nil {
			return
		}
		var failure responseError
		if json.Unmarshal(msg["error"], &failure) != nil || failure.Code != -32042 {
			return
		}
		forms := failure.urlForms()
		if len(forms) == 0 {
			return
		}
		w.missing = make(map[string]bool, len(forms))
		for _, f := range forms {
			id := f.Browser.id
			if id == "" || w.missing[id] {
				w.cancel(nil)
				return
			}
			w.missing[id] = true
			w.remaining++
			for _, other := range s.calls {
				if _, claimed := other.missing[id]; other != w && claimed {
					// Ambiguous IDs still permit explicit manual confirmation.
					other.cancel(nil)
					w.cancel(nil)
				}
			}
		}
		return
	}
	if string(msg["method"]) != `"notifications/elicitation/complete"` || msg["id"] != nil || msg["error"] != nil || msg["result"] != nil {
		return
	}
	params, err := object(msg["params"])
	var id string
	if err != nil || !jsonString(params["elicitationId"], &id) || id == "" {
		return
	}
	for _, w := range s.calls {
		if !w.missing[id] || w.ctx.Err() != nil {
			continue
		}
		w.missing[id] = false
		w.remaining--
		if w.remaining == 0 {
			w.cancel(errURLsCompleted)
		}
	}
}

// Owner relays are tagged with the peer request ID so a delayed delivery can
// never confirm a later call that happens to reuse an elicitation ID.
func (s *urlCompletions) completedByOwner(id json.RawMessage) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if w := s.calls[string(id)]; w != nil && len(w.missing) > 0 {
		w.cancel(errURLsCompleted)
	}
}

// A legacy server can finish before the editor answers or after the tool returns.
// Reservations belong to one transport session. Take the callback under lock
// and publish outside it so duplicates cannot race with editor consent.
type legacyEditorURLs struct {
	mu      sync.Mutex
	pending map[string]*legacyEditorURL
}
type legacyEditorURL struct {
	peer    context.Context
	id      string
	expires time.Time
	seen    bool
	publish func()
}

func (s *legacyEditorURLs) reserve(id string, peer context.Context) *legacyEditorURL {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	for k, p := range s.pending {
		if !now.Before(p.expires) {
			delete(s.pending, k)
		}
	}
	if id == "" || len(s.pending) >= 32 || s.pending[id] != nil {
		return nil
	}
	if s.pending == nil {
		s.pending = make(map[string]*legacyEditorURL)
	}
	p := &legacyEditorURL{id: id, peer: peer, expires: now.Add(10 * time.Minute)}
	s.pending[id] = p
	return p
}
func (s *legacyEditorURLs) answer(p *legacyEditorURL, publish func()) {
	if p == nil {
		return
	}
	s.mu.Lock()
	if s.pending[p.id] != p {
		s.mu.Unlock()
		return
	}
	if publish == nil || !time.Now().Before(p.expires) {
		delete(s.pending, p.id)
		s.mu.Unlock()
		return
	}
	p.publish = publish
	if !p.seen {
		s.mu.Unlock()
		return
	}
	delete(s.pending, p.id)
	s.mu.Unlock()
	publish()
}
func (s *legacyEditorURLs) complete(id string) {
	s.mu.Lock()
	p := s.pending[id]
	if p == nil {
		s.mu.Unlock()
		return
	}
	if !time.Now().Before(p.expires) {
		delete(s.pending, id)
		s.mu.Unlock()
		return
	}
	p.seen = true
	publish := p.publish
	if publish != nil {
		delete(s.pending, id)
	}
	s.mu.Unlock()
	if publish != nil {
		publish()
	}
}
func (s *legacyEditorURLs) reset() {
	s.mu.Lock()
	s.pending = nil
	s.mu.Unlock()
}

func (s *legacyEditorURLs) detach(peer context.Context) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for id, p := range s.pending {
		if p.peer == peer {
			delete(s.pending, id)
		}
	}
}
