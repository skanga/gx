package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

type subscription struct {
	mu           sync.Mutex
	id           string
	acknowledged bool
	stop         context.CancelFunc
}

func (s *subscription) start(id int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.id = strconv.Itoa(id)
	s.acknowledged = false
}

// A terminal message can arrive on another HTTP request's stream.
func (s *subscription) end() {
	s.id = ""
	if s.stop != nil {
		s.stop()
	}
}

// Return true when a response completes the outstanding listen or the server
// cancels it. Unscoped list changes also occur on legacy connections.
func (c *rpcClient) observe(msg map[string]json.RawMessage) bool {
	if string(msg["jsonrpc"]) != `"2.0"` {
		return false
	}
	if string(msg["method"]) == `"notifications/elicitation/complete"` && msg["id"] == nil && msg["result"] == nil && msg["error"] == nil {
		params, _ := object(msg["params"])
		var id string
		if jsonString(params["elicitationId"], &id) {
			c.editorURLs.complete(id)
		}
		return false
	}
	if string(msg["method"]) == `"notifications/progress"` && msg["id"] == nil {
		if msg["result"] == nil && msg["error"] == nil {
			c.receiveProgress(msg["params"])
		}
		return false
	}
	s := &c.notices
	s.mu.Lock()
	defer s.mu.Unlock()
	if msg["method"] == nil {
		if s.id != "" && string(msg["id"]) == s.id {
			s.end()
			return true
		}
		return false
	}
	if msg["id"] != nil {
		return false
	}
	var p struct {
		Meta          map[string]json.RawMessage `json:"_meta"`
		Notifications map[string]bool
		RequestID     json.RawMessage
	}
	if params := msg["params"]; params != nil && json.Unmarshal(params, &p) != nil {
		return false
	}
	sid := p.Meta["io.modelcontextprotocol/subscriptionId"]
	switch string(msg["method"]) {
	case `"notifications/cancelled"`:
		if s.id != "" && string(p.RequestID) == s.id {
			s.end()
			return true
		}
	case `"notifications/subscriptions/acknowledged"`:
		if s.id != "" && string(sid) == s.id && !s.acknowledged {
			if len(p.Notifications) != 1 || !p.Notifications["toolsListChanged"] {
				id, _ := strconv.Atoi(s.id)
				s.end()
				if c.http == nil {
					c.cancelStdio(id)
				}
				return true
			}
			s.acknowledged = true
		}
	case `"notifications/tools/list_changed"`:
		if sid == nil || (s.id != "" && string(sid) == s.id && s.acknowledged) {
			c.generation.Add(1)
		}
	}
	return false
}

func (w *httpWire) listen(message map[string]any, c *rpcClient) {
	w.listener.Add(1)
	go func() {
		defer w.listener.Done()
		for tries := 0; ; {
			ctx, cancel := context.WithCancel(w.ctx)
			s := &c.notices
			s.mu.Lock()
			if s.id == "" {
				s.mu.Unlock()
				cancel()
				return
			}
			s.stop = cancel
			s.mu.Unlock()
			lost := w.listenOnce(ctx, message, c)
			cancel()
			s.mu.Lock()
			ended, acknowledged := s.id == "", s.acknowledged
			s.id, s.stop = "", nil
			s.mu.Unlock()
			if acknowledged {
				tries = 0
			}
			if !lost || ended || tries >= 8 || w.ctx.Err() != nil {
				return
			}
			delay := min(30*time.Second, time.Second<<tries)
			select {
			case <-w.ctx.Done():
				return
			case <-time.After(delay):
			}
			tries++
			message = c.listenRequest()
		}
	}()
}

// Only a transport loss reopens a listen. A protocol reply or a server
// refusal leaves the catalog to its normal TTL refresh.
func (w *httpWire) listenOnce(ctx context.Context, message map[string]any, c *rpcClient) bool {
	payload, err := json.Marshal(message)
	if err != nil {
		return false
	}
	req, err := w.newRequest(ctx, "POST", bytes.NewReader(payload))
	if err != nil {
		return false
	}
	req.Header.Set("Mcp-Protocol-Version", modernVersion)
	req.Header.Set("Mcp-Method", "subscriptions/listen")
	resp, err := w.send(req, true)
	if err != nil {
		return ctx.Err() == nil && !needsHTTPLogin(err)
	}
	defer resp.Body.Close()
	if !isEventStream(resp) {
		return false
	}
	return errors.Is(readEvents(resp.Body, c.observe), io.ErrUnexpectedEOF)
}

func (c *rpcClient) listenRequest() map[string]any {
	req := c.request("subscriptions/listen", map[string]any{"notifications": map[string]bool{"toolsListChanged": true}})
	c.notices.start(req["id"].(int))
	return req
}

// Legacy remote servers may offer a separate GET stream for session
// notifications. Reconnect only the listener when its stream breaks.
func (w *httpWire) stopLegacyListener() {
	if w.stopLegacy != nil {
		w.stopLegacy()
		w.listener.Wait()
		w.stopLegacy = nil
	}
}

func (w *httpWire) listenLegacy(c *rpcClient) {
	ctx, cancel := context.WithCancel(w.ctx)
	w.stopLegacy = cancel
	w.listener.Add(1)
	go func() {
		defer w.listener.Done()
		lastID := ""
		for attempts := 0; ctx.Err() == nil; attempts++ {
			lost := w.legacyListenOnce(ctx, c, lastID, func(id string) {
				attempts = 0
				if id != "" {
					lastID = id
				}
			})
			if !lost {
				return
			}
			if attempts >= 8 {
				return
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(min(30*time.Second, time.Second<<attempts)):
			}
		}
	}()
}

func isEventStream(resp *http.Response) bool {
	typ, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	encoding := resp.Header.Get("Content-Encoding")
	return resp.StatusCode == http.StatusOK && typ == "text/event-stream" && (encoding == "" || strings.EqualFold(encoding, "identity"))
}

func (w *httpWire) legacyListenOnce(ctx context.Context, c *rpcClient, lastID string, onEvent func(string)) bool {
	req, err := w.newRequest(ctx, http.MethodGet, nil)
	if err != nil {
		return false
	}
	req.Header.Set("Accept", "text/event-stream")
	if lastID != "" {
		req.Header.Set("Last-Event-ID", lastID)
	}
	resp, err := w.send(req, true)
	if err != nil {
		return ctx.Err() == nil && !needsHTTPLogin(err)
	}
	defer resp.Body.Close()
	if !isEventStream(resp) {
		if resp.StatusCode == http.StatusNotFound && req.Header.Get("Mcp-Session-Id") != "" {
			w.expired.Store(true)
			c.completions.endEditorWaits()
			c.editorURLs.reset()
			c.generation.Add(1)
		}
		return false
	}
	err = readEventStream(resp.Body, func(reply wireReply) bool {
		msg := reply.msg
		// Only the response on the original exchange can arm a tool's waiter.
		if msg["id"] == nil && msg["method"] != nil && msg["error"] == nil && msg["result"] == nil {
			c.completions.observe(msg)
			c.observe(msg)
		}
		return false
	}, maxMessageBytes, func(event streamEvent) { onEvent(event.id) }, nil)
	return errors.Is(err, io.ErrUnexpectedEOF)
}
