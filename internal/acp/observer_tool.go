package acp

import (
	"context"
	"errors"

	"gx/internal/model"
)

func (t *observedTurn) BeginTool(call model.Call, rerun bool) {
	b := captureBudget{enabled: t.capture, remaining: observerContentLimit}
	t.emit("tool.start", object{"call": b.call(call), "rerun": rerun}, b.truncated)
}

func observedToolStatus(status string) string {
	switch status {
	case "completed":
		return "success"
	case "cancelled":
		return "cancelled"
	default:
		return "failure"
	}
}

func (t *observedTurn) EndTool(call model.Call, status, output, errorName string, usage *model.Usage) {
	b := captureBudget{enabled: t.capture, remaining: observerContentLimit}
	data := object{"call": b.call(call), "status": observedToolStatus(status), "error": nil}
	if errorName != "" {
		data["error"] = errorName
		if t.capture {
			data["output"] = nil
		}
	} else if t.capture {
		data["output"] = b.text(output)
	}
	if usage != nil {
		data["usage"] = object{"inputTokens": usage.Input, "outputTokens": usage.Output, "webSearchRequests": nil}
	}
	t.emit("tool.end", data, b.truncated)
}

func (t *observedTurn) ToolResult(call model.Call, status, output string) {
	b := captureBudget{enabled: t.capture, remaining: observerContentLimit}
	result := "failure"
	if status == "completed" {
		result = "success"
	}
	data := object{"call": b.call(call), "status": result}
	if t.capture {
		data["output"] = b.text(output)
	}
	t.emit("tool.result", data, b.truncated)
}

func observerError(err error) any {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, context.Canceled):
		return "Cancelled"
	case errors.Is(err, context.DeadlineExceeded):
		return "Timeout"
	default:
		return "PermissionRequestFailed"
	}
}

func (t *observedTurn) BeginPermission(call model.Call) {
	b := captureBudget{enabled: t.capture, remaining: observerContentLimit}
	t.emit("permission.start", object{"call": b.call(call)}, b.truncated)
}

func (t *observedTurn) EndPermission(call model.Call, decision string, err error) {
	b := captureBudget{enabled: t.capture, remaining: observerContentLimit}
	data := object{"call": b.call(call)}
	data["decision"] = nil
	data["error"] = observerError(err)
	if decision != "" {
		data["decision"] = decision
		data["error"] = nil
	}
	t.emit("permission.end", data, b.truncated)
}

func (t *observedTurn) BeginApproval(callID, label string, externalID uint64) uint64 {
	requestID := t.nextOperation.Add(1)
	data := object{"requestId": requestID, "kind": "approval", "callId": callID, "externalId": externalID, "server": nil, "questionCount": 0}
	b := captureBudget{remaining: observerContentLimit}
	if t.capture {
		data["prompt"] = b.text(label)
		data["schemaJson"] = nil
		data["questions"] = []object{}
	}
	t.emit("wait.start", data, b.truncated)
	return requestID
}

func (t *observedTurn) EndApproval(id uint64, outcome string, err error) {
	data := object{"requestId": id, "outcome": outcome, "error": observerError(err)}
	if t.capture {
		data["answers"] = []string{}
	}
	t.emit("wait.end", data, false)
}
