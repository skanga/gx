package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"sync"
	"time"
)

var errURLsUnavailable = errors.New("server cannot confirm browser completion")
var errURLsCompleted = errors.New("server confirmed browser completion")

// One stdio server can have several gx peers waiting for different URLs. Only
// a response to the registered call can arm its waiter, and only its IDs count.
type urlCompletions struct {
	mu    sync.Mutex
	calls map[string]*urlWait
}

type urlWait struct {
	editor       *legacyEditorURLs
	reservations map[string]*legacyEditorURL
	ctx          context.Context
	cancel       context.CancelCauseFunc
	answered     bool
	remaining    int
	missing      map[string]bool
}

func (s *urlCompletions) watch(id int) (*urlWait, func()) {
	return s.watchFor(id, nil)
}

func (s *urlCompletions) watchFor(id int, editor *legacyEditorURLs) (*urlWait, func()) {
	key := strconv.Itoa(id)
	ctx, cancel := context.WithCancelCause(context.Background())
	w := &urlWait{ctx: ctx, cancel: cancel, editor: editor}
	s.mu.Lock()
	if s.calls == nil {
		s.calls = make(map[string]*urlWait)
	}
	s.calls[key] = w
	s.mu.Unlock()
	return w, func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		delete(s.calls, key)
		cancel(nil)
		for _, p := range w.reservations {
			editor.answer(p, nil)
		}
	}
}

func (s *urlCompletions) observe(msg map[string]json.RawMessage) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.calls) == 0 || string(msg["jsonrpc"]) != `"2.0"` {
		return
	}
	if msg["method"] == nil {
		w := s.calls[string(msg["id"])]
		if w == nil || w.answered {
			return
		}
		w.answered = true
		if msg["error"] == nil || msg["result"] != nil || w.ctx.Err() != nil {
			return
		}
		var failure responseError
		if json.Unmarshal(msg["error"], &failure) != nil || failure.Code != -32042 {
			return
		}
		forms, _ := failure.urlForms()
		if len(forms) == 0 {
			return
		}
		w.missing = make(map[string]bool, len(forms))
		if w.editor != nil {
			w.reservations = make(map[string]*legacyEditorURL, len(forms))
		}
		for _, f := range forms {
			id := f.Browser.id
			if id == "" || w.missing[id] {
				w.abandon()
				return
			}
			for _, other := range s.calls {
				if _, claimed := other.missing[id]; other != w && claimed {
					// Ambiguous IDs still permit explicit manual confirmation.
					other.abandon()
					w.abandon()
					if w.editor != nil {
						return
					}
				}
			}
			if w.editor != nil {
				p := w.editor.reserve(id, nil)
				if p == nil {
					w.abandon()
					return
				}
				w.reservations[id] = p
			}
			w.missing[id] = true
			w.remaining++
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
		if w.remaining == 0 && w.editor == nil {
			w.cancel(errURLsCompleted)
		}
	}
}

// Called with the completion registry locked. Remove editor callbacks before
// reusing an ambiguous or disconnected server's source IDs.
func (w *urlWait) abandon() {
	for _, p := range w.reservations {
		w.editor.answer(p, nil)
	}
	w.cancel(errURLsUnavailable)
}

// Owner relays are tagged with the peer request ID so a delayed delivery can
// never confirm a later call that happens to reuse an elicitation ID.
func (s *urlCompletions) completedByOwner(id json.RawMessage) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if w := s.calls[string(id)]; w != nil && w.editor == nil && len(w.missing) > 0 {
		w.cancel(errURLsCompleted)
	}
}

// A shared owner can outlive the peer request. Match both IDs before
// consuming a relayed completion, even when a later call reuses the URL ID.
func (s *urlCompletions) editorCompletedByOwner(request json.RawMessage, id string) {
	s.mu.Lock()
	w := s.calls[string(request)]
	var p *legacyEditorURL
	if w != nil {
		p = w.reservations[id]
	}
	s.mu.Unlock()
	if p != nil {
		w.editor.completeReservation(p)
	}
}

func (s *urlCompletions) unavailable(id json.RawMessage) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if w := s.calls[string(id)]; w != nil && w.editor != nil {
		w.abandon()
	}
}

func (s *urlCompletions) endEditorWaits() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, w := range s.calls {
		if w.editor != nil && w.answered {
			w.abandon()
		}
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
	s.mu.Unlock()
	s.completeReservation(p)
}

func (s *legacyEditorURLs) completeReservation(p *legacyEditorURL) {
	if p == nil {
		return
	}
	id := p.id
	s.mu.Lock()
	if s.pending[id] != p {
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
