package mcp

import (
	"bytes"
	"encoding/json"

	"gx/internal/jsonwire"
)

// EditorSchema preserves the MCP field order and numeric bounds. ACP omits
// JSON Schema dialect declarations and legacy enum display labels.
func (f Form) EditorSchema() (json.RawMessage, error) {
	if len(f.RequestedSchema) == 0 || jsonwire.ExceedsDepth(f.RequestedSchema, 128) {
		return nil, malformedRound
	}
	var out bytes.Buffer
	nodes := 0
	var write func(json.RawMessage) error
	write = func(raw json.RawMessage) error {
		nodes++
		if nodes > 4096 {
			return malformedRound
		}
		switch raw[0] {
		case '{':
			items, err := members(raw)
			if err != nil {
				return err
			}
			out.WriteByte('{')
			first := true
			for _, item := range items {
				if item.name == "$schema" || item.name == "enumNames" {
					continue
				}
				if !first {
					out.WriteByte(',')
				}
				first = false
				out.Write(item.key)
				out.WriteByte(':')
				if err := write(item.raw); err != nil {
					return err
				}
			}
			out.WriteByte('}')
		case '[':
			var values []json.RawMessage
			if err := json.Unmarshal(raw, &values); err != nil {
				return err
			}
			out.WriteByte('[')
			for i, value := range values {
				if i > 0 {
					out.WriteByte(',')
				}
				if err := write(value); err != nil {
					return err
				}
			}
			out.WriteByte(']')
		default:
			out.Write(raw)
		}
		return nil
	}
	if err := write(f.RequestedSchema); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}
