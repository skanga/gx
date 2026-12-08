package provider

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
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
					step := object{"type": "thought"}
					if part.Signature != "" {
						step["signature"] = part.Signature
					}
					if part.Summary != "" {
						step["summary"] = []object{{"type": "text", "text": part.Summary}}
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
	return strings.HasPrefix(strings.TrimSpace(raw), "{") && validJSONWithinDepth(raw, 64)
}

type googlePart struct{ Type, Text string }
type googleStep struct {
	Type, ID, Name, Signature string
	Summary, Content          []googlePart
	Arguments                 json.RawMessage
}
type googleEvent struct {
	Type  string `json:"event_type"`
	Index *int
	Step  googleStep
	Delta struct {
		Type, Text, Signature, Arguments string
		Content                          googlePart
	}
	Interaction struct {
		ID, Model, Status string
		Usage             *struct {
			Input   *int64 `json:"total_input_tokens"`
			Output  *int64 `json:"total_output_tokens"`
			Cached  *int64 `json:"total_cached_tokens"`
			Thought *int64 `json:"total_thought_tokens"`
		}
	}
}

type googleStreamStep struct {
	googleStep
	args, signature, summary strings.Builder
	stopped                  bool
}

func readGoogleReply(r io.Reader, emit func(string), name string, allowTools bool) (model.Message, error) {
	reader := newEventReader(r)
	msg := model.Message{Role: "assistant"}
	var content strings.Builder
	var steps []*googleStreamStep
	created := false
	appendText := func(text string) {
		content.WriteString(text)
		if emit != nil {
			emit(text)
		}
	}
	for {
		raw, err := reader.next()
		if err == io.EOF || raw == "[DONE]" {
			return model.Message{}, incompleteStream()
		}
		if err != nil {
			return model.Message{}, streamReadFailure(err)
		}
		var e googleEvent
		if err := decodeStreamEvent(raw, &e); err != nil {
			return model.Message{}, err
		}
		switch e.Type {
		case "interaction.created":
			if created {
				return model.Message{}, errInvalid
			}
			created = true
			msg.GenerationID = e.Interaction.ID
			msg.ServedModel = e.Interaction.Model
		case "step.start":
			if !created || e.Index == nil || *e.Index != len(steps) || len(steps) >= 4096 || e.Step.Type == "" {
				return model.Message{}, errInvalid
			}
			s := &googleStreamStep{googleStep: e.Step}
			steps = append(steps, s)
			switch s.Type {
			case "function_call":
				if !allowTools || !functionToolName.MatchString(s.Name) {
					return model.Message{}, errInvalid
				}
			case "model_output":
				for _, part := range s.Content {
					if part.Type == "text" {
						appendText(part.Text)
					}
				}
			case "thought":
				s.signature.WriteString(s.Signature)
				for _, part := range s.Summary {
					if part.Type == "text" {
						s.summary.WriteString(part.Text)
					}
				}
			}
		case "step.delta", "step.stop":
			if e.Index == nil || *e.Index < 0 || *e.Index >= len(steps) {
				return model.Message{}, errInvalid
			}
			s := steps[*e.Index]
			if s.stopped {
				return model.Message{}, errInvalid
			}
			if e.Type == "step.stop" {
				s.stopped = true
				continue
			}
			switch e.Delta.Type {
			case "text":
				if s.Type != "model_output" {
					return model.Message{}, errInvalid
				}
				appendText(e.Delta.Text)
			case "thought_signature":
				if s.Type != "thought" {
					return model.Message{}, errInvalid
				}
				s.signature.WriteString(e.Delta.Signature)
			case "thought_summary":
				if s.Type != "thought" {
					return model.Message{}, errInvalid
				}
				if e.Delta.Content.Type == "text" {
					s.summary.WriteString(e.Delta.Content.Text)
				}
			case "arguments_delta":
				if s.Type != "function_call" {
					return model.Message{}, errInvalid
				}
				s.args.WriteString(e.Delta.Arguments)
			}
		case "error", "interaction.failed":
			return model.Message{}, errors.New("Gemini interaction failed")
		case "interaction.completed":
			if !created {
				return model.Message{}, errInvalid
			}
			for _, s := range steps {
				if !s.stopped {
					return model.Message{}, errInvalid
				}
				switch s.Type {
				case "thought":
					if s.signature.Len()+s.summary.Len() > 0 {
						if msg.Gemini == nil {
							msg.Gemini = &model.GeminiReplay{Model: name}
						}
						msg.Gemini.Thoughts = append(msg.Gemini.Thoughts, model.GeminiThought{Signature: s.signature.String(), Summary: s.summary.String()})
					}
				case "function_call":
					args := s.args.String()
					if args == "" {
						args = string(s.Arguments)
					}
					if args == "" {
						args = "{}"
					}
					if !googleArguments(args) {
						return model.Message{}, errInvalid
					}
					msg.Calls = append(msg.Calls, model.Call{ID: s.ID, Name: s.Name, Arguments: args})
				}
			}
			assignReplyCallIDs(msg.Calls)
			msg.Content = content.String()
			if u := e.Interaction.Usage; u != nil {
				msg.Usage = &model.Usage{Input: u.Input, Output: u.Output, CacheRead: u.Cached, Reasoning: u.Thought}
			}
			switch e.Interaction.Status {
			case "completed", "requires_action":
				if (e.Interaction.Status == "requires_action") != (len(msg.Calls) > 0) {
					return model.Message{}, errInvalid
				}
				return msg, nil
			case "incomplete":
				return msg, model.ErrOutputLimit
			default:
				return model.Message{}, errors.New("Gemini interaction did not complete")
			}
		}
	}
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
