package mcp

import (
	"bytes"
	"encoding/json"
	"io"
	"strings"
)

// ModelResultWithoutCopies removes plain text copies of structuredContent only
// when the complete reduced envelope fits. On overflow the caller can retain
// the original text, size and handle for its usual preview.
func ModelResultWithoutCopies(text string, limit uint64) (string, bool) {
	if !strings.Contains(text, `"structuredContent"`) {
		return "", false
	}
	outer, err := members([]byte(text))
	if err != nil {
		return "", false
	}
	for i, entry := range outer {
		if entry.name != "result" {
			continue
		}
		result, err := members(entry.raw)
		if err != nil {
			return "", false
		}
		var structured json.RawMessage
		content := -1
		for j, field := range result {
			switch field.name {
			case "isError":
				if string(field.raw) != "false" {
					return "", false
				}
			case "structuredContent":
				structured = field.raw
			case "content":
				content = j
			}
		}
		if content < 0 || len(structured) == 0 || string(structured) == "null" || uint64(len(structured)) > limit {
			return "", false
		}
		if bytes.Contains(structured, []byte(`\u`)) {
			if _, err := commandJSON(structured); err != nil {
				return "", false
			}
		}
		dec := json.NewDecoder(bytes.NewReader(structured))
		dec.UseNumber()
		value, reason := decodeToolValue(dec, 0)
		if reason != "" {
			return "", false
		}
		var items []json.RawMessage
		if json.Unmarshal(result[content].raw, &items) != nil {
			return "", false
		}
		kept := items[:0]
		for _, raw := range items {
			if !copiesStructuredValue(raw, value) {
				kept = append(kept, raw)
			}
		}
		if len(kept) == len(items) {
			return "", false
		}
		result[content].raw, err = json.Marshal(kept)
		if err != nil {
			return "", false
		}
		outer[i].raw = commandObject(result)
		out := commandObject(outer)
		if uint64(len(out)) <= limit {
			return string(out), true
		}
	}
	return "", false
}

func copiesStructuredValue(raw json.RawMessage, expected any) bool {
	fields, err := object(raw)
	var kind string
	if err != nil || len(fields) != 2 || json.Unmarshal(fields["type"], &kind) != nil || kind != "text" {
		return false
	}
	var text string
	if json.Unmarshal(fields["text"], &text) != nil {
		return false
	}
	d := json.NewDecoder(strings.NewReader(text))
	d.UseNumber()
	if !matchesStructuredValue(d, expected) {
		return false
	}
	_, err = d.Token()
	if err != io.EOF {
		return false
	}
	// encoding/json replaces lone UTF-16 surrogates. They cannot establish
	// equality with a literal replacement character in the structured value.
	if strings.Contains(text, `\u`) {
		_, err = commandJSON(json.RawMessage(text))
		return err == nil
	}
	return true
}

// Walk the candidate against the known shape. An unrelated deep or wide text
// item never needs its own tree. Number tokens retain their full precision.
func matchesStructuredValue(d *json.Decoder, expected any) bool {
	tok, err := d.Token()
	if err != nil {
		return false
	}
	switch want := expected.(type) {
	case map[string]any:
		if tok != json.Delim('{') {
			return false
		}
		seen := make(map[string]bool)
		for d.More() {
			key, err := d.Token()
			name, ok := key.(string)
			field, exists := want[name]
			if err != nil || !ok || !exists || seen[name] || !matchesStructuredValue(d, field) {
				return false
			}
			seen[name] = true
		}
		end, err := d.Token()
		return err == nil && end == json.Delim('}') && len(seen) == len(want)
	case []any:
		if tok != json.Delim('[') {
			return false
		}
		for _, item := range want {
			if !d.More() || !matchesStructuredValue(d, item) {
				return false
			}
		}
		end, err := d.Token()
		return err == nil && end == json.Delim(']')
	default:
		return tok == expected
	}
}
