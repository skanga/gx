package acp

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"regexp"
	"time"
	"unicode/utf8"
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
	sessionID, executionID, turnID string
	capture                        bool
	step                           uint64
}

var observerTurnID = regexp.MustCompile("^[a-zA-Z0-9._-]{1,128}$")

func (s *server) beginObservedTurn(v *active, rawID json.RawMessage, prompt string, resumed bool) *observedTurn {
	if v.hooks == nil {
		return nil
	}
	var nonce [16]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return nil
	}
	t := &observedTurn{server: s, sessionID: v.a.Session.ID(), executionID: hex.EncodeToString(nonce[:]), capture: v.hooks.capture}
	if json.Unmarshal(rawID, &t.turnID) != nil || !observerTurnID.MatchString(t.turnID) {
		t.turnID = t.executionID
	}
	data := object{"resumed": resumed}
	truncated := false
	if t.capture {
		const limit = 64 * 1024
		if len(prompt) > limit {
			n := limit
			for !utf8.RuneStart(prompt[n]) {
				n--
			}
			prompt = prompt[:n]
			truncated = true
		}
		data["input"] = prompt
	}
	t.emit("turn.start", data, truncated)
	return t
}

func (t *observedTurn) emit(kind string, data object, truncated bool) {
	_ = t.server.send(object{"method": "libfx/hook", "params": object{
		"version": 1, "sessionId": t.sessionID, "rootSessionId": t.sessionID, "sourceSessionId": nil, "parentSessionId": nil, "workId": nil,
		"turnId": t.turnID, "executionId": t.executionID, "stepIndex": t.step, "timestamp": time.Now().UnixMilli(),
		"type": kind, "data": data, "contentCaptured": t.capture, "contentTruncated": truncated,
	}})
}

func (t *observedTurn) beginStep(step uint64) {
	if t.step == step {
		return
	}
	if t.step != 0 {
		t.emit("step.end", object{}, false)
	}
	t.step = step
	t.emit("step.start", object{}, false)
}

func (t *observedTurn) end(outcome string) {
	if t.step != 0 {
		t.emit("step.end", object{}, false)
	}
	t.step = 0
	t.emit("turn.end", object{"outcome": outcome, "error": nil}, false)
}
