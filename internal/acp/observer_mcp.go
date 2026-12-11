package acp

import (
	"context"
	"errors"

	"gx/internal/mcp"
)

// A shell follower and a legacy MCP callback may run on another goroutine.
// Both report the step that issued the call.
type observedMCPStep struct {
	turn *observedTurn
	step uint64
}

func (t *observedTurn) MCPObserver() mcp.Observer {
	return &observedMCPStep{turn: t, step: t.step}
}

func (s *observedMCPStep) BeginMCP(callID, server, tool, transport string) uint64 {
	id := s.turn.nextOperation.Add(1)
	s.turn.emitAt(s.step, "mcp.start", object{"operationId": id, "callId": callID, "server": server, "tool": tool, "transport": transport}, false)
	return id
}

func (s *observedMCPStep) MCPRequest(operation, request uint64) {
	s.turn.emitAt(s.step, "mcp.request", object{"operationId": operation, "requestId": request, "requestIdKind": "engine"}, false)
}

func (s *observedMCPStep) EndMCP(operation uint64, status, errorName string) {
	var failure *string
	if errorName != "" {
		failure = &errorName
	}
	s.turn.emitAt(s.step, "mcp.end", object{"operationId": operation, "status": status, "error": failure}, false)
}

func (s *observedMCPStep) beginInput(callID, server, prompt string, form mcp.Form, externalID uint64) uint64 {
	id := s.turn.nextOperation.Add(1)
	kind := "mcp_form"
	if form.Browser != nil {
		kind = "mcp_url"
	}
	data := object{"requestId": id, "externalId": externalID, "kind": kind, "callId": callID, "server": server, "questionCount": 0}
	b := captureBudget{remaining: observerContentLimit}
	if s.turn.capture {
		data["prompt"] = b.text(prompt)
		data["questions"] = []object{}
		data["schemaJson"] = nil
		if form.RequestedSchema != nil {
			data["schemaJson"] = b.text(string(form.RequestedSchema))
		}
	}
	s.turn.emitAt(s.step, "wait.start", data, b.truncated)
	return id
}

func (s *observedMCPStep) endInput(id uint64, form mcp.Form, answer mcp.FormAnswer, err error) {
	outcome := "failed"
	var failure any
	var canonical []byte
	switch {
	case errors.Is(err, mcp.ErrOperationTimeout):
		outcome, failure = "timed_out", "McpOperationTimedOut"
	case errors.Is(err, context.DeadlineExceeded):
		outcome, failure = "timed_out", "Timeout"
	case errors.Is(err, context.Canceled):
		outcome, failure = "cancelled", "Cancelled"
	case err == nil:
		canonical, err = form.CanonicalResponse(answer)
		if err == nil {
			switch answer.Action {
			case "accept":
				outcome = "accepted"
			case "decline":
				outcome = "denied"
			case "cancel":
				outcome = "cancelled"
			}
		}
	}
	data := object{"requestId": id, "outcome": outcome, "error": failure}
	b := captureBudget{remaining: observerContentLimit}
	if s.turn.capture {
		answers := []string{}
		if canonical != nil && form.Browser == nil {
			answers = append(answers, b.text(string(canonical)))
		}
		data["answers"] = answers
	}
	s.turn.emitAt(s.step, "wait.end", data, b.truncated)
}
