package acp

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"

	"gx/internal/agent"
	"gx/internal/model"
	"gx/internal/provider"
	"gx/internal/session"
)

type steer struct {
	id             json.RawMessage
	text           string
	inputID        string
	deferInterrupt bool
}
type editorSteering struct {
	mu        sync.Mutex
	saved     *session.Session
	turnID    string
	promptID  json.RawMessage
	pending   []steer
	absorbed  []json.RawMessage
	bytes     int
	closed    bool
	interrupt context.CancelCauseFunc
	handoff   context.CancelCauseFunc
}

var steeringClosed = &rpcError{-32600, "Steering input closed"}

func undeliveredSteer() *rpcError {
	return &rpcError{-32600, "Steering prompt was not delivered because the turn ended first; send it as a new prompt"}
}

// A non-text steer needs its own turn. Interrupt a streaming reply now,
// but let a tool finish and save its result before ending the turn.
func (q *editorSteering) requestHandoff(cancel context.CancelCauseFunc) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if !q.closed {
		q.handoff = cancel
		if q.interrupt != nil {
			cancel(agent.ErrEditorPromptCancelled)
		}
	}
}

// beginReply limits interruption to this model request. A tool announcement
// disarms it for the rest of the request, even if text resumes afterwards.
func (q *editorSteering) beginReply(parent context.Context) (context.Context, func()) {
	ctx, cancel := context.WithCancelCause(parent)
	q.mu.Lock()
	q.interrupt = cancel
	if q.handoff != nil {
		q.handoff(agent.ErrEditorPromptCancelled)
	} else if len(q.pending) > 0 {
		cancel(session.ErrSteered)
	}
	q.mu.Unlock()
	disarm := func() {
		q.mu.Lock()
		q.interrupt = nil
		q.mu.Unlock()
	}
	return provider.WithToolStreamStart(ctx, disarm), func() { disarm(); cancel(nil) }
}

func (q *editorSteering) enqueue(p packet) *rpcError {
	var params map[string]json.RawMessage
	var blocks []map[string]any
	if json.Unmarshal(p.Params, &params) != nil || json.Unmarshal(params["prompt"], &blocks) != nil || blocks == nil {
		return &rpcError{-32602, "Steering prompts accept text content blocks only"}
	}
	var joined strings.Builder
	for _, block := range blocks {
		value, ok := block["text"].(string)
		if block["type"] != "text" || !ok {
			return &rpcError{-32602, "Steering prompts accept text content blocks only"}
		}
		if joined.Len() > 0 {
			joined.WriteByte('\n')
		}
		joined.WriteString(value)
	}
	text := joined.String()
	switch {
	case len(text) == 0:
		return &rpcError{-32602, "Steering prompt text cannot be empty"}
	case len(text) > 64<<10:
		return &rpcError{-32602, "Steering prompt text exceeds the 64 KiB limit"}
	}
	return q.add(steer{id: p.ID, text: text})
}

func (q *editorSteering) add(input steer) *rpcError {
	text := input.text
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.closed {
		return steeringClosed
	}
	if len(q.pending) >= 64 || q.bytes+len(text) > 1<<20 {
		return &rpcError{-32600, "Steering queue is full"}
	}
	if input.inputID == "" && strings.Trim(text, " \t\r\n") == "/compact" {
		return &rpcError{-32600, "Compaction cannot steer a running turn"}
	}
	if input.inputID != "" && slices.ContainsFunc(q.pending, func(item steer) bool { return item.inputID == input.inputID }) {
		return &rpcError{-32602, "Duplicate steering input ID"}
	}
	next := append(slices.Clip(q.pending), input)
	if issue := q.persist(next); issue != nil {
		return issue
	}
	q.pending = next
	q.bytes += len(text)
	if !input.deferInterrupt && q.interrupt != nil {
		q.interrupt(session.ErrSteered)
	}
	return nil
}

// The SDK confirms the interrupt after the caller receives acceptance.
// A withdrawal, tool announcement or natural boundary can win that race.
func (q *editorSteering) interruptPending(id string) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.closed || q.interrupt == nil {
		return
	}
	for _, msg := range q.pending {
		if msg.inputID == id && msg.deferInterrupt {
			q.interrupt(session.ErrSteered)
			return
		}
	}
}

func (q *editorSteering) persist(next []steer) *rpcError {
	var texts []string
	var host []session.HostSteer
	for _, msg := range next {
		if msg.inputID == "" {
			texts = append(texts, msg.text)
		} else {
			host = append(host, session.HostSteer{TurnID: q.turnID, ID: msg.inputID, Text: msg.text})
		}
	}
	if err := q.saved.SaveEditorSteering(texts, host); err != nil {
		return &rpcError{-32603, err.Error()}
	}
	return nil
}

func (s *server) reportUndelivered(saved *session.Session) error {
	draft, err := saved.TakeRestoredDraft()
	if err != nil || draft == nil || len(draft.Prompts) == 0 {
		return err
	}
	texts := make([]string, len(draft.Prompts))
	for i, prompt := range draft.Prompts {
		texts[i] = prompt.Content
	}
	prefix := "1 prompt you sent before gx stopped was not delivered"
	if len(texts) > 1 {
		prefix = fmt.Sprintf("%d prompts you sent before gx stopped were not delivered", len(texts))
	}
	return s.update(saved.ID(), object{"sessionUpdate": "agent_message_chunk", "content": object{"type": "text", "text": prefix + ":\n\n" + strings.Join(texts, "\n\n")}})
}

func (q *editorSteering) place(s *server, v *active, partial string) (bool, error) {
	q.mu.Lock()
	if q.handoff != nil {
		q.handoff(agent.ErrEditorPromptCancelled)
		q.mu.Unlock()
		return false, context.Canceled
	}
	batch := q.pending
	if len(batch) == 0 {
		q.mu.Unlock()
		return false, nil
	}
	inputs := make([]model.Message, len(batch))
	for i, msg := range batch {
		inputs[i] = model.Message{Content: msg.text, ClientTurnID: msg.inputID}
	}
	_, err := v.a.Session.PlaceSteering(inputs, partial)
	if err != nil {
		q.mu.Unlock()
		return false, err
	}
	q.pending = nil
	q.bytes = 0
	for _, msg := range batch {
		if msg.inputID == "" {
			q.absorbed = append(q.absorbed, msg.id)
		}
	}
	q.mu.Unlock()
	id := v.a.Session.ID()
	for _, msg := range batch {
		err := s.update(id, object{"sessionUpdate": "user_message_chunk", "messageId": newMessageID(), "content": object{"type": "text", "text": msg.text}, "_meta": steeringMetadata(msg.id, msg.inputID)})
		if err != nil {
			return true, err
		}
	}
	return true, nil
}

func (q *editorSteering) finish(handoff bool) ([]json.RawMessage, []steer, *rpcError) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.closed = true
	absorbed, pending := q.absorbed, q.pending
	q.absorbed, q.pending = nil, nil
	if len(pending) > 0 {
		var held, dropped []steer
		for _, msg := range pending {
			if msg.inputID == "" {
				dropped = append(dropped, msg)
			} else if handoff {
				held = append(held, msg)
			}
		}
		return absorbed, dropped, q.persist(held)
	}
	return absorbed, pending, nil
}

func steeringMetadata(id json.RawMessage, inputID string) object {
	if inputID != "" {
		return object{"fx": object{"steering": object{"inputId": inputID}}}
	}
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
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil {
		return
	}
	id := fields["requestId"]
	if len(id) == 0 {
		return
	}
	q := v.steering
	if sameRequestID(q.promptID, id) {
		v.cancel(agent.ErrEditorPromptCancelled)
		return
	}
	q.mu.Lock()
	for i, msg := range q.pending {
		if !q.closed && sameRequestID(msg.id, id) {
			next := slices.Delete(slices.Clone(q.pending), i, i+1)
			if issue := q.persist(next); issue != nil {
				q.mu.Unlock()
				return
			}
			q.bytes -= len(msg.text)
			q.pending = next
			q.mu.Unlock()
			s.reply(msg.id, steeringOutcome("cancelled", "dropped"), nil)
			return
		}
	}
	q.mu.Unlock()
}

func sameRequestID(a, b json.RawMessage) bool {
	if len(a) == 0 || len(b) == 0 {
		return false
	}
	if string(a) == string(b) {
		return true
	}
	if a[0] != '"' || b[0] != '"' {
		left, errA := strconv.ParseInt(string(a), 10, 64)
		right, errB := strconv.ParseInt(string(b), 10, 64)
		return errA == nil && errB == nil && left == right
	}
	var left, right string
	return json.Unmarshal(a, &left) == nil && json.Unmarshal(b, &right) == nil && left == right
}

func (q *editorSteering) withdraw(id string) (any, *rpcError) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.closed {
		return object{"result": "already_placed"}, nil
	}
	for i, msg := range q.pending {
		if msg.inputID != id {
			continue
		}
		next := slices.Delete(slices.Clone(q.pending), i, i+1)
		if issue := q.persist(next); issue != nil {
			return nil, issue
		}
		q.bytes -= len(msg.text)
		q.pending = next
		return object{"result": "withdrawn"}, nil
	}
	return object{"result": "already_placed"}, nil
}
