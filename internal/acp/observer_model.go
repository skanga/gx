package acp

import (
	"encoding/json"
	"unicode/utf8"

	"gx/internal/agent"
	"gx/internal/jsonwire"
	"gx/internal/model"
)

const observerEntryLimit = 128
const observerContentLimit = 64 * 1024

type captureBudget struct {
	enabled   bool
	remaining int
	truncated bool
}

func (b *captureBudget) text(text string) string {
	n := min(b.remaining, len(text))
	if n < len(text) {
		b.truncated = true
		for n > 0 && !utf8.RuneStart(text[n]) {
			n--
		}
	}
	b.remaining -= n
	return text[:n]
}

func (b *captureBudget) entries(n int) int {
	if n > observerEntryLimit {
		b.truncated = true
		return observerEntryLimit
	}
	return n
}

func (b *captureBudget) calls(calls []model.Call) []object {
	result := make([]object, b.entries(len(calls)))
	for i := range result {
		result[i] = b.call(calls[i])
	}
	return result
}

func (b *captureBudget) call(c model.Call) object {
	provenance := "fx_local"
	if c.HostedName != "" {
		provenance = "provider_executed"
	}
	item := object{"callId": c.ID, "name": c.Name, "provenance": provenance}
	if b.enabled {
		item["argumentsJson"] = b.text(c.Arguments)
	}
	return item
}

func (b *captureBudget) messages(messages []model.Message, newestFirst bool) []object {
	count := b.entries(len(messages))
	messages = messages[len(messages)-count:]
	result := make([]object, count)
	for i := range result {
		index := i
		if newestFirst {
			index = count - i - 1
		}
		m := messages[index]
		item := object{"role": m.Role, "content": b.text(m.Content), "imageCount": len(m.Images), "toolCallId": nil, "toolName": nil, "toolResultStatus": nil, "toolCalls": b.calls(m.Calls)}
		if m.ToolCallID != "" {
			item["toolCallId"] = m.ToolCallID
		}
		if m.Role == "tool" {
			status := "success"
			if m.ToolFailed {
				status = "failure"
			}
			item["toolResultStatus"] = status
		}
		result[index] = item
	}
	return result
}

func (t *observedTurn) BeginModel(request agent.ObservedModelRequest) uint64 {
	history, tools := request.History, request.Tools
	purpose := request.Purpose
	t.nextModel++
	if purpose == "turn" {
		purpose = "agent"
	}
	system := 0
	for system < len(history) && history[system].Role == "system" {
		system++
	}
	data := object{"modelCallId": t.nextModel, "parentCallId": nil, "purpose": purpose, "model": request.Model, "toolChoice": request.ToolChoice, "maxOutputTokens": nil, "messageCount": len(history) - system}
	if request.ParentCallID != "" {
		data["parentCallId"] = request.ParentCallID
	}
	b := captureBudget{enabled: t.capture, remaining: observerContentLimit}
	if t.capture {
		data["messages"] = b.messages(history[system:], true)
		data["instructions"] = b.messages(history[:system], false)
	}
	items := make([]object, b.entries(len(tools)))
	for i := range items {
		items[i] = object{"name": tools[i].Name}
		if t.capture {
			items[i]["description"] = b.text(tools[i].Description)
		}
	}
	if t.capture {
		for i := range items {
			items[i]["inputSchemaJson"] = nil
			raw, err := json.Marshal(tools[i].Parameters)
			if err != nil || len(raw) > 8192 || len(raw) > b.remaining || jsonwire.ExceedsDepth(raw, 256) {
				b.truncated = true
				continue
			}
			items[i]["inputSchemaJson"] = b.text(string(raw))
		}
	}
	data["tools"] = items
	t.emit("model.start", data, b.truncated)
	return t.nextModel
}

func (t *observedTurn) ModelAdmitted(id uint64) {
	t.emit("model.admitted", object{"modelCallId": id}, false)
}

func (t *observedTurn) ModelOutputStarted(id uint64) {
	t.emit("model.output_start", object{"modelCallId": id}, false)
}

func (t *observedTurn) EndModel(id uint64, record model.CallRecord, reply model.Message) {
	data := object{"modelCallId": id, "error": nil, "cancelled": record.Outcome == "cancelled"}
	b := captureBudget{enabled: t.capture, remaining: observerContentLimit}
	if record.Outcome == "completed" {
		if t.capture {
			data["output"] = b.text(reply.Content)
		}
		data["finishReason"] = record.Finish
		if record.Finish == "tool_calls" {
			data["finishReason"] = "tool-calls"
		}
		data["generationId"], data["provider"] = nil, nil
		if reply.GenerationID != "" {
			data["generationId"] = reply.GenerationID
		}
		if reply.ServedBy != "" {
			data["provider"] = reply.ServedBy
		}
		u := reply.Usage
		if u == nil {
			u = &model.Usage{}
		}
		data["usage"] = object{"inputTokens": u.Input, "outputTokens": u.Output, "cacheReadTokens": u.CacheRead, "cacheWriteTokens": u.CacheWrite, "reasoningTokens": u.Reasoning}
		data["toolCalls"] = b.calls(reply.Calls)
	} else if record.Outcome == "cancelled" {
		data["error"] = "Cancelled"
	} else {
		data["error"] = record.Failure
	}
	t.emit("model.end", data, b.truncated)
}
