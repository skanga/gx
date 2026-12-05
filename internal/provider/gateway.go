package provider

import (
	"encoding/json"
	"errors"
	"io"
	"strings"

	"gx/internal/model"
)

func gatewayFiles(images []model.Image) []object {
	parts := make([]object, 0, len(images))
	for _, img := range images {
		parts = append(parts, object{"type": "file", "mediaType": img.MediaType, "data": object{"type": "data", "data": img.Base64}})
	}
	return parts
}

func gatewayBody(history []model.Message, tools []model.Tool) object {
	prompt := make([]object, 0, len(history))
	names := map[string]string{}
	for i := 0; i < len(history); {
		m := history[i]
		i++
		if m.Role == "tool" {
			var parts, files []object
			for {
				kind := "text"
				if m.ToolFailed {
					kind = "error-text"
				}
				output := object{"type": kind, "value": m.Content}
				parts = append(parts, object{"type": "tool-result", "toolCallId": m.ToolCallID, "toolName": names[m.ToolCallID], "output": output})
				files = append(files, gatewayFiles(m.Images)...)
				if i == len(history) || history[i].Role != "tool" {
					break
				}
				m = history[i]
				i++
			}
			prompt = append(prompt, object{"role": "tool", "content": parts})
			if len(files) > 0 {
				prompt = append(prompt, object{"role": "user", "content": files})
			}
			continue
		}
		if m.Role == "system" || m.Role == "developer" {
			prompt = append(prompt, object{"role": "system", "content": m.Content})
			continue
		}
		if m.Role != "user" && m.Role != "assistant" {
			continue
		}
		parts := make([]object, 0)
		if m.Content != "" {
			parts = append(parts, object{"type": "text", "text": m.Content})
		}
		parts = append(parts, gatewayFiles(m.Images)...)
		for _, call := range m.Calls {
			names[call.ID] = call.Name
			parts = append(parts, object{"type": "tool-call", "toolCallId": call.ID, "toolName": call.Name, "input": json.RawMessage(call.Arguments)})
		}
		prompt = append(prompt, object{"role": m.Role, "content": parts})
	}
	defs := make([]object, 0, len(tools))
	for _, t := range tools {
		defs = append(defs, object{"type": "function", "name": t.Name, "description": t.Description, "inputSchema": t.Parameters})
	}
	return object{"prompt": prompt, "tools": defs, "toolChoice": object{"type": "auto"}}
}

func readGatewayReply(body io.Reader, emit func(string), name string) (model.Message, error) {
	var zero model.Message
	reader := newEventReader(body)
	var text strings.Builder
	var generation, served string
	var calls []model.Call
	type pending struct {
		name    string
		args    strings.Builder
		ended   bool
		invalid bool
	}
	inputs := map[string]*pending{}
	for {
		data, err := reader.next()
		if err == io.EOF {
			return zero, incompleteStream()
		}
		if err != nil {
			return zero, streamReadFailure(err)
		}
		var event struct {
			Type, ID, Delta, ToolName, ToolCallID, ModelID string
			ProviderExecuted                               bool
			Input                                          json.RawMessage
			FinishReason                                   struct{ Unified string }
			Usage                                          struct {
				InputTokens  struct{ Total, CacheRead, CacheWrite *int64 }
				OutputTokens struct{ Total *int64 }
			}
		}
		if err := decodeStreamEvent(data, &event); err != nil {
			return zero, err
		}
		switch event.Type {
		case "response-metadata":
			generation, served = event.ID, event.ModelID
		case "text-delta":
			text.WriteString(event.Delta)
			if emit != nil && event.Delta != "" {
				emit(event.Delta)
			}
		case "tool-input-start":
			if event.ID != "" {
				if input := inputs[event.ID]; input == nil {
					inputs[event.ID] = &pending{name: event.ToolName}
				} else if input.name != event.ToolName || input.ended {
					input.invalid = true
				}
			}
		case "tool-input-delta":
			if input := inputs[event.ID]; input != nil {
				if input.ended {
					input.invalid = true
				} else {
					input.args.WriteString(event.Delta)
				}
			}
		case "tool-input-end":
			if input := inputs[event.ID]; input != nil {
				input.ended = true
			}
		case "tool-call":
			if event.ProviderExecuted {
				continue
			}
			raw := string(event.Input)
			if strings.HasPrefix(raw, "\"") {
				if json.Unmarshal(event.Input, &raw) != nil {
					return zero, errInvalid
				}
			}
			if input := inputs[event.ToolCallID]; input != nil {
				if event.ToolName == "" {
					event.ToolName = input.name
				}
				if len(event.Input) == 0 && input.ended && !input.invalid && input.name == event.ToolName {
					raw = input.args.String()
				}
				delete(inputs, event.ToolCallID)
			}
			if event.ToolName == "" {
				return zero, errInvalid
			}
			calls = append(calls, functionCall(event.ToolCallID, event.ToolName, raw, 256))
		case "error":
			if isContextOverflow(data) {
				return zero, model.ErrContextOverflow
			}
			return zero, errors.New("gateway reported a stream error")
		case "finish":
			msg := assistantReply(text.String(), generation, name, served)
			in, out := event.Usage.InputTokens, event.Usage.OutputTokens
			for _, count := range []*int64{in.Total, in.CacheRead, in.CacheWrite, out.Total} {
				if count != nil && *count < 0 {
					return zero, errInvalid
				}
			}
			if in.Total != nil || out.Total != nil || in.CacheRead != nil || in.CacheWrite != nil {
				msg.Usage = &model.Usage{Input: in.Total, Output: out.Total, CacheRead: in.CacheRead, CacheWrite: in.CacheWrite}
			}
			assignReplyCallIDs(calls)
			msg.Calls = calls
			switch event.FinishReason.Unified {
			case "stop", "tool-calls":
				return msg, nil
			case "length":
				msg.OutputCut = &model.OutputCut{Skipped: len(inputs)}
				return msg, model.ErrOutputLimit
			default:
				return zero, errInvalid
			}
		}
	}
}
