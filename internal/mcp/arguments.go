package mcp

import (
	"bytes"
	"encoding/json"
	"io"
	"strconv"
	"strings"
)

// RepairArguments converts only top-level strings whose property schema
// names one concrete JSON type. Preserve the original bytes on a no-op.
func RepairArguments(schema json.RawMessage, args string) string {
	if len(schema) == 0 || len(schema) > 256<<10 || len(args) > 1<<20 {
		return args
	}
	root, err := object(schema)
	if err != nil {
		return args
	}
	properties, err := object(root["properties"])
	if err != nil || len(properties) == 0 {
		return args
	}
	values, ok := argumentValue(args).(map[string]any)
	if !ok {
		return args
	}
	// Keep field order and number spellings, including in embedded objects.
	reader := json.NewDecoder(strings.NewReader(args))
	_, _ = reader.Token() // argumentValue checked the complete object.
	var patched strings.Builder
	last := 0
	for reader.More() {
		key, _ := reader.Token()
		name := key.(string)
		var raw json.RawMessage
		_ = reader.Decode(&raw)
		text, ok := values[name].(string)
		if !ok {
			continue
		}
		var kind string
		// Match the schema key exactly, including case.
		p, err := object(properties[name])
		if err != nil || json.Unmarshal(p["type"], &kind) != nil {
			continue
		}
		var value any
		switch kind {
		case "number", "integer":
			if !argumentNumber(text, kind == "integer") {
				continue
			}
			value = json.Number(text)
		case "boolean":
			if text != "true" && text != "false" {
				continue
			}
			value = text == "true"
		case "object":
			value, ok = argumentValue(text).(map[string]any)
			if !ok {
				continue
			}
		case "array":
			value, ok = argumentValue(text).([]any)
			if !ok {
				continue
			}
		default:
			continue
		}
		values[name] = value
		end := int(reader.InputOffset())
		patched.WriteString(args[last : end-len(raw)])
		patched.WriteString(text)
		last = end
	}
	if last == 0 {
		return args
	}
	remaining := 4096
	if !withinSchemaBounds(values, 0, &remaining) {
		return args
	}
	patched.WriteString(args[last:])
	var out bytes.Buffer
	if json.Compact(&out, []byte(patched.String())) != nil || out.Len() > 1<<20 {
		return args
	}
	return out.String()
}

func argumentValue(text string) any {
	decoder := json.NewDecoder(strings.NewReader(text))
	decoder.UseNumber()
	value, reason := decodeToolValue(decoder, 0)
	if reason != "" {
		return nil
	}
	if _, err := decoder.Token(); err != io.EOF {
		return nil
	}
	return value
}

// Test integrality in decimal without rounding a float or expanding a
// potentially large exponent. The original lexeme is sent to the server.
func argumentNumber(text string, integer bool) bool {
	if len(text) == 0 || len(text) > 4096 || (text[0] != '-' && (text[0] < '0' || text[0] > '9')) || strings.TrimSpace(text) != text || !json.Valid([]byte(text)) {
		return false
	}
	mantissa := strings.TrimPrefix(text, "-")
	exp := 0
	if i := strings.IndexAny(mantissa, "eE"); i >= 0 {
		n, err := strconv.Atoi(mantissa[i+1:])
		if err != nil || n < -1000000 || n > 1000000 {
			return false
		}
		exp = n
		mantissa = mantissa[:i]
	}
	if i := strings.IndexByte(mantissa, '.'); i >= 0 {
		exp -= len(mantissa) - i - 1
		mantissa = mantissa[:i] + mantissa[i+1:]
	}
	digits := strings.TrimRight(mantissa, "0")
	if digits == "" {
		return true
	}
	exp += len(mantissa) - len(digits)
	return exp >= -1000000 && exp <= 1000000 && (!integer || exp >= 0)
}
