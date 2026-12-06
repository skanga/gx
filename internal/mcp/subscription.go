package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"strconv"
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
	resp, err := w.client.Do(req)
	if err != nil {
		return ctx.Err() == nil
	}
	defer resp.Body.Close()
	typ, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if resp.StatusCode != 200 || typ != "text/event-stream" || (resp.Header.Get("Content-Encoding") != "" && resp.Header.Get("Content-Encoding") != "identity") {
		return false
	}
	return errors.Is(readEvents(resp.Body, c.observe), io.ErrUnexpectedEOF)
}

func (c *rpcClient) listenRequest() map[string]any {
	req := c.request("subscriptions/listen", map[string]any{"notifications": map[string]bool{"toolsListChanged": true}})
	c.notices.start(req["id"].(int))
	return req
}
