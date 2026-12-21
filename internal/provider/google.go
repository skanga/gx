package provider

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"

	"gx/internal/jsonwire"
	"gx/internal/model"
)

const googleAuthHelp = "run gx login google for a Google AI Ultra plan, run gx login google --api-key, or set GEMINI_API_KEY"

const GoogleDefaultModel = "gemini-4-neon"

func (c *Client) google() bool { return c.Connection == nil && c.Protocol == "google" }

func googleBody(name, effort string, history []model.Message, tools []model.Tool) (object, error) {
	config := object{"thinking_summaries": "auto"}
	if slices.Contains(googleCatalogRow(name, listedGoogleModel{}).Efforts, effort) {
		config["thinking_level"] = effort
	}
	body := object{"model": name, "stream": true, "store": false, "generation_config": config}
	if len(tools) > 0 {
		defs := make([]object, 0, len(tools))
		for _, tool := range tools {
			defs = append(defs, object{"type": "function", "name": tool.Name, "description": tool.Description, "parameters": tool.Parameters})
		}
		body["tools"] = defs
		config["tool_choice"] = "auto"
	}
	var instructions []string
	input := make([]object, 0, len(history))
	calls := map[string]string{}
	for _, m := range history {
		switch m.Role {
		case "system", "developer":
			if m.Content != "" {
				instructions = append(instructions, m.Content)
			}
		case "user":
			parts := []object{}
			if m.Content != "" || len(m.Images) == 0 {
				parts = append(parts, object{"type": "text", "text": m.Content})
			}
			for _, img := range m.Images {
				parts = append(parts, object{"type": "image", "mime_type": img.MediaType, "data": img.Base64})
			}
			input = append(input, object{"type": "user_input", "content": parts})
		case "assistant":
			replay := m.Gemini != nil && m.Gemini.Model == name && len(m.Gemini.Thoughts) > 0
			if replay {
				for _, part := range m.Gemini.Thoughts {
					step := object{"type": "thought", "signature": part.Signature}
					if !part.OmitSummary {
						summary := []object{}
						if part.Summary != "" {
							summary = append(summary, object{"type": "text", "text": part.Summary})
						}
						for _, text := range part.SummaryParts {
							summary = append(summary, object{"type": "text", "text": text})
						}
						step["summary"] = summary
					}
					input = append(input, step)
				}
			}
			if m.Content != "" {
				input = append(input, object{"type": "model_output", "content": []object{{"type": "text", "text": m.Content}}})
			}
			if !replay && len(m.Calls) > 0 {
				input = append(input, object{"type": "thought", "signature": "skip_thought_signature_validator"})
			}
			for _, call := range m.Calls {
				if !googleArguments(call.Arguments) {
					return nil, errors.New("invalid Gemini tool arguments in history")
				}
				calls[call.ID] = call.Name
				input = append(input, object{"type": "function_call", "id": call.ID, "name": call.Name, "arguments": json.RawMessage(call.Arguments)})
			}
		case "tool":
			name, ok := calls[m.ToolCallID]
			if !ok {
				return nil, errors.New("missing Gemini tool call in history")
			}
			input = append(input, object{"type": "function_result", "call_id": m.ToolCallID, "name": name, "result": object{"content": m.Content}, "is_error": m.ToolFailed})
		}
	}
	body["input"] = input
	if len(instructions) > 0 {
		body["system_instruction"] = strings.Join(instructions, "\n\n")
	}
	return body, nil
}

func googleArguments(raw string) bool {
	return strings.HasPrefix(strings.TrimSpace(raw), "{") && jsonwire.ValidWithinDepth(raw, 64)
}
