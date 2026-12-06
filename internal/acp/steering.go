package acp

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"
)

type steer struct {
	id   json.RawMessage
	text string
}
type editorSteering struct {
	mu       sync.Mutex
	promptID json.RawMessage
	pending  []steer
	absorbed []json.RawMessage
	bytes    int
	closed   bool
}

var steeringClosed = &rpcError{-32600, "Steering input closed"}

func undeliveredSteer() *rpcError {
	return &rpcError{-32600, "Steering prompt was not delivered because the turn ended first; send it as a new prompt"}
}

func (q *editorSteering) enqueue(p packet) *rpcError {
	var params struct {
		Prompt []struct {
			Type string
			Text *string
		}
	}
	if json.Unmarshal(p.Params, &params) != nil || params.Prompt == nil {
		return &rpcError{-32602, "Steering prompts accept text content blocks only"}
	}
	var joined strings.Builder
	for _, block := range params.Prompt {
		if block.Type != "text" || block.Text == nil {
			return &rpcError{-32602, "Steering prompts accept text content blocks only"}
		}
		if joined.Len() > 0 {
			joined.WriteByte('\n')
		}
		joined.WriteString(*block.Text)
	}
	text := joined.String()
	switch {
	case len(text) == 0:
		return &rpcError{-32602, "Steering prompt text cannot be empty"}
	case len(text) > 64<<10:
		return &rpcError{-32602, "Steering prompt text exceeds the 64 KiB limit"}
	case strings.Trim(text, " \t\r\n") == "/compact":
		return &rpcError{-32600, "Compaction cannot steer a running turn"}
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.closed {
		return steeringClosed
	}
	if len(q.pending) >= 64 || q.bytes+len(text) > 1<<20 {
		return &rpcError{-32600, "Steering queue is full"}
	}
	q.pending = append(q.pending, steer{p.ID, text})
	q.bytes += len(text)
	return nil
}

func (q *editorSteering) place(s *server, v *active, partial string) (bool, error) {
	q.mu.Lock()
	batch := q.pending
	if len(batch) == 0 {
		q.mu.Unlock()
		return false, nil
	}
	texts := make([]string, len(batch))
	for i, msg := range batch {
		texts[i] = msg.text
	}
	first, err := v.a.Session.PlaceSteering(texts, partial)
	if err != nil {
		q.mu.Unlock()
		return false, err
	}
	q.pending = nil
	q.bytes = 0
	for _, msg := range batch {
		q.absorbed = append(q.absorbed, msg.id)
	}
	q.mu.Unlock()
	id := v.a.Session.ID()
	for i, msg := range batch {
		err := s.update(id, object{"sessionUpdate": "user_message_chunk", "messageId": fmt.Sprintf("%s-%d-user_message_chunk", id, first+i), "content": object{"type": "text", "text": msg.text}, "_meta": steeringMetadata(msg.id)})
		if err != nil {
			return true, err
		}
	}
	return true, nil
}

func (q *editorSteering) finish() ([]json.RawMessage, []steer) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.closed = true
	absorbed, pending := q.absorbed, q.pending
	q.absorbed, q.pending = nil, nil
	return absorbed, pending
}

func steeringMetadata(id json.RawMessage) object {
	return object{"fx": object{"steering": object{"requestId": id}}}
}

func steeringOutcome(reason, delivery string) object {
	return object{"stopReason": reason, "_meta": object{"fx": object{"steering": delivery}}}
}

func (s *server) cancelRequest(raw json.RawMessage) {
	v := s.active
	if v == nil || !v.busy() || v.steering == nil {
		return
	}
	var p struct{ RequestID json.RawMessage }
	if json.Unmarshal(raw, &p) != nil || len(p.RequestID) == 0 {
		return
	}
	q := v.steering
	if sameRequestID(q.promptID, p.RequestID) {
		v.cancel(nil)
		return
	}
	q.mu.Lock()
	for i, msg := range q.pending {
		if !q.closed && sameRequestID(msg.id, p.RequestID) {
			q.bytes -= len(msg.text)
			q.pending = slices.Delete(q.pending, i, i+1)
			q.mu.Unlock()
			s.reply(msg.id, steeringOutcome("cancelled", "dropped"), nil)
			return
		}
	}
	q.mu.Unlock()
}

func sameRequestID(a, b json.RawMessage) bool {
	if string(a) == string(b) {
		return true
	}
	if len(a) == 0 || len(b) == 0 || a[0] != '"' || b[0] != '"' {
		return false
	}
	var left, right string
	return json.Unmarshal(a, &left) == nil && json.Unmarshal(b, &right) == nil && left == right
}
