package mcp

import (
	"bytes"
	"encoding/json"
	"errors"
	"strconv"
	"unicode/utf16"
)

var (
	errInvalidContent = errors.New("MCP protocol failure: InvalidContent")
	errMetadataLimit  = errors.New("MCP protocol failure: MetadataLimitExceeded")
)

// fx measures compact JSON with UTF-8 strings and the original number tokens.
func resultMetadata(raw json.RawMessage) (map[string]any, error) {
	if raw == nil {
		return nil, nil
	}
	if len(raw) == 0 || raw[0] != '{' {
		return nil, errInvalidContent
	}
	const limit = 128 << 10
	if len(raw) > limit && !compactMetadataFits(raw, limit) {
		return nil, errMetadataLimit
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	value, reason := decodeToolValue(d, 0)
	fields, ok := value.(map[string]any)
	if !ok || reason != "" {
		return nil, errInvalidContent
	}
	return fields, nil
}

// The enclosing result has passed Unicode and JSON validation. Count its
// compact form before allocating objects or arrays from a large server reply.
func compactMetadataFits(raw []byte, limit int) bool {
	inString := false
	for i := 0; i < len(raw); i++ {
		size := 1
		c := raw[i]
		switch {
		case c == '"':
			inString = !inString
		case !inString && (c == ' ' || c == '\t' || c == '\r' || c == '\n'):
			continue
		case inString && c == '\\':
			i++
			switch raw[i] {
			case 'u':
				code, _ := strconv.ParseUint(string(raw[i+1:i+5]), 16, 16)
				i += 4
				r := rune(code)
				if utf16.IsSurrogate(r) {
					low, _ := strconv.ParseUint(string(raw[i+3:i+7]), 16, 16)
					i += 6
					r = utf16.DecodeRune(r, rune(low))
				}
				size = jsonRuneBytes(r)
			default:
				if raw[i] != '/' {
					size = 2
				}
			}
		}
		limit -= size
		if limit < 0 {
			return false
		}
	}
	return true
}

func validateResultAnnotations(raw json.RawMessage) error {
	fields, err := resultMetadata(raw)
	if err != nil || fields == nil {
		return err
	}
	if value, present := fields["audience"]; present {
		roles, ok := value.([]any)
		if !ok || len(roles) > 2 {
			return errInvalidContent
		}
		for _, role := range roles {
			if role != "user" && role != "assistant" {
				return errInvalidContent
			}
		}
	}
	if value, present := fields["priority"]; present {
		num, ok := value.(json.Number)
		priority, err := num.Float64()
		if !ok || err != nil || priority < 0 || priority > 1 {
			return errInvalidContent
		}
	}
	if !optionalText(fields, "lastModified", titleLimit) {
		return errInvalidContent
	}
	return nil
}
