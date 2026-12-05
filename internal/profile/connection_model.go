package profile

import (
	"bytes"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"gx/internal/model"
)

type ConnectionEffort struct {
	Name   string
	Fields map[string]json.RawMessage
}

func (p *ModProvider) ModelMetadata(id string) ConnectionModel {
	for _, m := range p.Models {
		if m.ID == id {
			return m
		}
	}
	return p.Defaults
}

func (m ConnectionModel) EffortNames() []string {
	names := make([]string, len(m.Efforts))
	for i, level := range m.Efforts {
		names[i] = level.Name
	}
	return names
}

func parseConnectionModel(protocol string, raw json.RawMessage, base ConnectionModel) (ConnectionModel, error) {
	fields, err := modMembers(raw)
	if err != nil {
		return base, err
	}
	var window, output uint32
	for _, field := range fields {
		var dest any
		switch field.name {
		case "context_window":
			dest = &window
		case "max_output_tokens":
			dest = &output
		case "supports_vision":
			base.Vision = new(bool)
			dest = base.Vision
		case "supports_tool_use":
			base.ToolUse = new(bool)
			dest = base.ToolUse
		case "output_limit_field":
			dest = &base.OutputField
		case "request":
			base.Request, err = requestFields(protocol, field.raw)
		case "reasoning_efforts":
			base.Efforts, err = connectionEfforts(protocol, field.raw)
		default:
			return base, fmt.Errorf("unknown model field %q", field.name)
		}
		if dest != nil {
			if string(field.raw) == "null" || json.Unmarshal(field.raw, dest) != nil {
				return base, fmt.Errorf("invalid %s", field.name)
			}
		}
		if err != nil {
			return base, fmt.Errorf("%s: %w", field.name, err)
		}
		switch field.name {
		case "context_window", "max_output_tokens":
			if window == 0 && field.name == "context_window" || output == 0 && field.name == "max_output_tokens" {
				return base, fmt.Errorf("%s must be positive", field.name)
			}
		case "output_limit_field":
			if protocol != "openai-chat-completions" || base.OutputField != "max_tokens" && base.OutputField != "max_completion_tokens" {
				return base, fmt.Errorf("invalid output_limit_field")
			}
		}
	}
	if window != 0 && output >= window {
		return base, fmt.Errorf("max_output_tokens must be less than context_window")
	}
	if window != 0 {
		base.ContextWindow = window
	}
	if output != 0 {
		base.MaxOutputTokens = output
	}
	return base, nil
}

func connectionEfforts(protocol string, raw json.RawMessage) ([]ConnectionEffort, error) {
	items, err := modMembers(raw)
	if err != nil {
		return nil, err
	}
	if len(items) > 16 {
		return nil, fmt.Errorf("too many effort levels")
	}
	levels := make([]ConnectionEffort, 0, len(items))
	for _, item := range items {
		name, err := model.ParseEffort(item.name)
		if err != nil || name == "auto" {
			return nil, fmt.Errorf("invalid effort name %q", item.name)
		}
		fields, err := requestFields(protocol, item.raw)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
		levels = append(levels, ConnectionEffort{name, fields})
	}
	return levels, nil
}

func requestFields(protocol string, raw json.RawMessage) (map[string]json.RawMessage, error) {
	owned := "model messages stream stream_options tools tool_choice parallel_tool_calls max_tokens max_completion_tokens response_format"
	switch protocol {
	case "openai-responses":
		owned = "model input instructions stream store tools tool_choice parallel_tool_calls max_output_tokens include text"
	case "anthropic-messages":
		owned = "model messages system stream tools tool_choice max_tokens"
	}
	reserved := strings.Fields(owned)
	items, err := modMembers(raw)
	if err != nil {
		return nil, err
	}
	if len(items) > 32 {
		return nil, fmt.Errorf("too many request fields")
	}
	fields := make(map[string]json.RawMessage, len(items))
	total := 0
	for _, item := range items {
		if item.name == "" || len(item.name) > 128 {
			return nil, fmt.Errorf("invalid request field name")
		}
		if slices.Contains(reserved, item.name) {
			return nil, fmt.Errorf("gx sets request field %q", item.name)
		}
		if err := validateFragmentValue(item.raw, 16); err != nil {
			return nil, err
		}
		var compact bytes.Buffer
		if err := json.Compact(&compact, item.raw); err != nil {
			return nil, err
		}
		total += len(item.name) + compact.Len()
		if total > 16<<10 {
			return nil, fmt.Errorf("request fields exceed 16 KiB")
		}
		fields[item.name] = compact.Bytes()
	}
	return fields, nil
}

func validateFragmentValue(raw json.RawMessage, remaining int) error {
	switch raw[0] {
	case '{', '[':
		if remaining == 0 {
			return fmt.Errorf("request field is nested too deeply")
		}
	default:
		return nil
	}
	if raw[0] == '{' {
		fields, err := modMembers(raw)
		if err != nil {
			return err
		}
		for _, f := range fields {
			if err := validateFragmentValue(f.raw, remaining-1); err != nil {
				return err
			}
		}
	} else {
		var items []json.RawMessage
		if err := json.Unmarshal(raw, &items); err != nil {
			return err
		}
		for _, v := range items {
			if err := validateFragmentValue(v, remaining-1); err != nil {
				return err
			}
		}
	}
	return nil
}
