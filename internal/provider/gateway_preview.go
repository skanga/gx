package provider

import (
	"encoding/json"
	"fmt"
	"strings"
)

// Unknown event names can contain arbitrary provider or user text.
func gatewayEventType(s string) string {
	switch s {
	case "response-metadata", "text-start", "text-delta", "text-end",
		"reasoning-start", "reasoning-delta", "reasoning-end", "tool-input-start",
		"tool-input-delta", "tool-input-end", "tool-call", "tool-result", "source",
		"file", "raw", "error", "start", "start-step", "finish-step", "finish":
		return s
	}
	return "unknown"
}

// Read in wire order. Only the first six fields at each of two levels
// contribute shapes, and no field names or values enter the preview.
func gatewayEventPreview(data string) (string, string) {
	dec := json.NewDecoder(strings.NewReader(data))
	dec.UseNumber()
	kind := "invalid"
	preview, err := gatewayValueShape(dec, 0, &kind)
	if err != nil {
		return "invalid", "<preview-error>"
	}
	return kind, preview
}

func gatewayValueShape(dec *json.Decoder, depth int, kind *string) (string, error) {
	token, err := dec.Token()
	if err != nil {
		return "", err
	}
	switch val := token.(type) {
	case string:
		if depth == 1 && kind != nil {
			*kind = gatewayEventType(val)
		}
		return fmt.Sprintf("<string_bytes=%d>", len(val)), nil
	case json.Number:
		return "<number>", nil
	case bool:
		return "<bool>", nil
	case nil:
		return "<null>", nil
	case json.Delim:
		n := 0
		var values []string
		var raw json.RawMessage
		for dec.More() {
			var key json.Token
			if val == '{' {
				key, err = dec.Token()
				if err != nil {
					return "", err
				}
			}
			n++
			var eventType *string
			if depth == 0 && key == "type" {
				eventType = kind
			}
			show := val == '{' && depth < 2 && n <= 6
			if !show && eventType == nil {
				if err := dec.Decode(&raw); err != nil {
					return "", err
				}
				continue
			}
			shape, err := gatewayValueShape(dec, depth+1, eventType)
			if err != nil {
				return "", err
			}
			if show {
				values = append(values, shape)
			}
		}
		if _, err := dec.Token(); err != nil {
			return "", err
		}
		if val == '[' {
			return fmt.Sprintf("<array_len=%d>", n), nil
		}
		if len(values) == 0 {
			return fmt.Sprintf("<object_fields=%d>", n), nil
		}
		if n > 6 {
			values = append(values, "...")
		}
		return fmt.Sprintf("<object_fields=%d values=[%s]>", n, strings.Join(values, ",")), nil
	}
	return "", errInvalid
}
