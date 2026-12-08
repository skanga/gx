package provider

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"gx/internal/model"
)

const googleKeyHelp = "run gx login google --api-key or set GEMINI_API_KEY"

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
					summary := []object{}
					if part.Summary != "" {
						summary = append(summary, object{"type": "text", "text": part.Summary})
					}
					step := object{"type": "thought", "signature": part.Signature, "summary": summary}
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
	return strings.HasPrefix(strings.TrimSpace(raw), "{") && validJSONWithinDepth(raw, 64)
}

var googlePlanLimit = regexp.MustCompile("(?i)reached today's .*? limit")
var googleDailyRate = regexp.MustCompile(`(?i)rate limit exceeded(?: for model \S+)? \(limit: ([0-9]+) (?:tokens|requests) per day\)`)

// Format a daily quota notice using the requested model, so text and credentials
// echoed by the server never enter the session.
func googleDailyLimit(raw []byte, name, after string) error {
	var envelope struct {
		Error struct {
			Message string
			Details []struct {
				Type       string `json:"@type"`
				RetryDelay string
				Violations []struct {
					QuotaID    string
					QuotaValue json.RawMessage
				}
			}
		}
	}
	if json.Unmarshal(raw, &envelope) != nil {
		return nil
	}
	rate := googleDailyRate.FindStringSubmatch(envelope.Error.Message)
	daily := googlePlanLimit.MatchString(envelope.Error.Message) || rate != nil
	unavailable := rate != nil && strings.Trim(rate[1], "0") == ""
	for _, d := range envelope.Error.Details {
		switch d.Type {
		case "type.googleapis.com/google.rpc.QuotaFailure":
			for _, v := range d.Violations {
				if strings.Contains(v.QuotaID, "PerDay") {
					daily = true
					value := strings.Trim(string(v.QuotaValue), `"`)
					unavailable = unavailable || value == "null" || strings.Trim(value, "0") == ""
				}
			}
		case "type.googleapis.com/google.rpc.RetryInfo":
			if seconds, ok := strings.CutSuffix(d.RetryDelay, "s"); ok {
				if _, err := strconv.ParseUint(seconds, 10, 32); err == nil {
					after = seconds
				}
			}
		}
	}
	if unavailable {
		return googleUnavailable{httpFailure{status: 429, detail: "Gemini model " + name + " is unavailable on this route. Switch to a supported Gemini model."}}
	}
	if !daily {
		return nil
	}
	detail := "Daily limit reached for " + name
	if seconds, err := strconv.ParseUint(strings.TrimSpace(after), 10, 64); err == nil {
		hours, minutes := seconds/3600, seconds%3600/60
		var parts []string
		if hours > 0 {
			parts = append(parts, fmt.Sprintf("%d h", hours))
		}
		if minutes > 0 {
			parts = append(parts, fmt.Sprintf("%d min", minutes))
		}
		if len(parts) == 0 {
			parts = append(parts, "under a minute")
		}
		detail += "; resets in " + strings.Join(parts, " ")
	}
	return httpFailure{status: 429, quota: true, detail: detail + ". Switch models or try again after reset."}
}

type googleUnavailable struct{ httpFailure }

func (googleUnavailable) FailureKind() string { return "invalid_request" }
