package acp

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"regexp"
	"sync/atomic"
	"time"

	"gx/internal/agent"
)

type observerHooks struct{ capture bool }

func parseObserverHooks(top, nested json.RawMessage) (*observerHooks, *rpcError) {
	if top == nil {
		top = nested
	}
	if top == nil {
		return nil, nil
	}
	var options map[string]json.RawMessage
	if json.Unmarshal(top, &options) != nil || options == nil {
		return nil, &rpcError{-32602, "Invalid hooks"}
	}
	switch string(options["captureContent"]) {
	case "", "false":
		return &observerHooks{}, nil
	case "true":
		return &observerHooks{capture: true}, nil
	default:
		return nil, &rpcError{-32602, "Invalid hooks"}
	}
}

type observedTurn struct {
	server                         *server
	rootID                         string
	parentID, workID               *string
	sessionID, executionID, turnID string
	capture                        bool
	step, nextModel                uint64
	nextOperation                  atomic.Uint64
}

var observerTurnID = regexp.MustCompile("^[a-zA-Z0-9._-]{1,128}$")

func clientTurnID(rawID json.RawMessage) string {
	var turnID string
	if json.Unmarshal(rawID, &turnID) != nil || !observerTurnID.MatchString(turnID) {
		turnID = ""
	}
	return turnID
}

func (s *server) beginObservedTurn(v *active, rawID json.RawMessage, prompt string, resumed bool) *observedTurn {
	turnID := clientTurnID(rawID)
	id := v.a.Session.ID()
	return s.startObservedTurn(v.hooks.Load(), id, id, nil, nil, turnID, prompt, resumed)
}

func (s *server) childObserver(v *active) func(string, string, string, string, bool) agent.TurnObserver {
	rootID := v.a.Session.ID()
	return func(parentID, childID, workID, prompt string, resumed bool) agent.TurnObserver {
		t := s.startObservedTurn(v.hooks.Load(), rootID, childID, &parentID, &workID, workID, prompt, resumed)
		if t == nil {
			return nil
		}
		return t
	}
}

func (s *server) startObservedTurn(hooks *observerHooks, rootID, sessionID string, parentID, workID *string, turnID, prompt string, resumed bool) *observedTurn {
	// Match the fx hook bridge capacities. Never truncate an ID and risk attributing events to another turn.
	if hooks == nil || len(sessionID) > 255 || len(turnID) > 128 {
		return nil
	}
	var nonce [16]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return nil
	}
	t := &observedTurn{server: s, rootID: rootID, sessionID: sessionID, parentID: parentID, workID: workID, executionID: hex.EncodeToString(nonce[:]), turnID: turnID, capture: hooks.capture}
	if t.turnID == "" {
		t.turnID = t.executionID
	}
	data := object{"resumed": resumed}
	budget := captureBudget{remaining: observerContentLimit}
	if t.capture {
		data["input"] = budget.text(prompt)
	}
	t.emit("turn.start", data, budget.truncated)
	return t
}

func (t *observedTurn) emit(kind string, data object, truncated bool) {
	t.emitAt(t.step, kind, data, truncated)
}

func (t *observedTurn) emitAt(step uint64, kind string, data object, truncated bool) {
	if t.server.closing.Load() {
		return
	}
	_ = t.server.send(object{"method": "libfx/hook", "params": object{
		"version": 1, "sessionId": t.sessionID, "rootSessionId": t.rootID, "sourceSessionId": t.parentID, "parentSessionId": t.parentID, "workId": t.workID,
		"turnId": t.turnID, "executionId": t.executionID, "stepIndex": step, "timestamp": time.Now().UnixMilli(),
		"type": kind, "data": data, "contentCaptured": t.capture, "contentTruncated": truncated,
	}})
}

func (t *observedTurn) BeginStep(step uint64) {
	if t.step == step {
		return
	}
	if t.step != 0 {
		t.emit("step.end", object{}, false)
	}
	t.step = step
	t.emit("step.start", object{}, false)
}

func (t *observedTurn) End(outcome string) {
	if t.step != 0 {
		t.emit("step.end", object{}, false)
	}
	t.step = 0
	t.emit("turn.end", object{"outcome": outcome, "error": nil}, false)
}

func (t *observedTurn) Delegation(callID, childID, workID, operationID, phase string) {
	var operation *string
	if operationID != "" {
		operation = &operationID
	}
	t.emit("delegation", object{"callId": callID, "childSessionId": childID, "workId": workID, "operationId": operation, "phase": phase}, false)
}
