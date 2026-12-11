package provider

import (
	"context"
	"errors"

	"gx/internal/model"
)

var errUnexpectedStructuredCall = errors.New("unexpected tool call in structured response")

// ResponseFormat describes the JSON document requested from a model.
type ResponseFormat struct {
	Name, Description string
	Schema            map[string]any
}

// StructuredTurn requests one document. It leaves validation of the document's
// fields to the caller, which knows the expected records and their order.
func (c *Client) StructuredTurn(ctx context.Context, name string, history []model.Message, format ResponseFormat) (model.Message, error) {
	if !functionToolName.MatchString(format.Name) || format.Schema == nil {
		return model.Message{}, errors.New("invalid structured response format")
	}
	msg, err := c.turn(ctx, history, nil, nil, name, "", false, false, &format)
	if len(msg.Calls) > 0 {
		return model.Message{Usage: msg.Usage}, errUnexpectedStructuredCall
	}
	return msg, err
}

func (c *Client) applyResponseFormat(body object, format ResponseFormat) {
	if c.google() {
		body["response_format"] = object{"type": "text", "mime_type": "application/json", "schema": format.Schema}
		return
	}
	spec := object{"name": format.Name}
	if format.Description != "" {
		spec["description"] = format.Description
	}
	if c.anthropic() {
		spec["input_schema"] = format.Schema
		body["tools"] = []object{spec}
		body["tool_choice"] = object{"type": "tool", "name": format.Name}
		return
	}
	spec["schema"] = format.Schema
	if c.Protocol == "gateway" {
		spec["type"] = "json"
		body["responseFormat"] = spec
		return
	}
	if c.responses() {
		spec["type"] = "json_schema"
		spec["strict"] = true
		body["text"] = object{"format": spec}
	} else {
		body["response_format"] = object{"type": "json_schema", "json_schema": spec}
	}
}
