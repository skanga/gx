package mcp

import (
	"bytes"
	"encoding/json"
	"mime"
	"strconv"
	"sync"
)

type subscription struct {
	mu           sync.Mutex
	id           string
	acknowledged bool
}

func (s *subscription) start(id int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.id = strconv.Itoa(id)
	s.acknowledged = false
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
			s.id = ""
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
			s.id = ""
			return true
		}
	case `"notifications/subscriptions/acknowledged"`:
		if s.id != "" && string(sid) == s.id {
			if len(p.Notifications) != 1 || !p.Notifications["toolsListChanged"] {
				s.id = ""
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
	payload, err := json.Marshal(message)
	if err != nil {
		return
	}
	req, err := w.newRequest(w.ctx, "POST", bytes.NewReader(payload))
	if err != nil {
		return
	}
	req.Header.Set("Mcp-Protocol-Version", modernVersion)
	req.Header.Set("Mcp-Method", "subscriptions/listen")
	w.listener.Add(1)
	go func() {
		defer w.listener.Done()
		defer func() { c.notices.mu.Lock(); c.notices.id = ""; c.notices.mu.Unlock() }()
		resp, err := w.client.Do(req)
		if err != nil {
			return
		}
		defer resp.Body.Close()
		typ, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type"))
		if resp.StatusCode != 200 || typ != "text/event-stream" || (resp.Header.Get("Content-Encoding") != "" && resp.Header.Get("Content-Encoding") != "identity") {
			return
		}
		_ = readEvents(resp.Body, c.observe)
	}()
}
