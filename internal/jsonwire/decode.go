package jsonwire

import (
	"bytes"
	"encoding/json"
	"io"
	"iter"
	"strings"
)

// ValidWithinDepth checks nesting and rejects duplicate object keys.
func ValidWithinDepth(raw string, maxDepth int) bool {
	d := json.NewDecoder(strings.NewReader(raw))
	d.UseNumber()
	var visit func(int) bool
	visit = func(depth int) bool {
		t, err := d.Token()
		if err != nil {
			return false
		}
		open, ok := t.(json.Delim)
		if !ok {
			return true
		}
		if depth >= maxDepth || (open != '{' && open != '[') {
			return false
		}
		var seen map[string]bool
		if open == '{' {
			seen = make(map[string]bool)
		}
		for d.More() {
			if seen != nil {
				key, err := d.Token()
				k, ok := key.(string)
				if err != nil || !ok || seen[k] {
					return false
				}
				seen[k] = true
			}
			if !visit(depth + 1) {
				return false
			}
		}
		_, err = d.Token()
		return err == nil
	}
	if !visit(0) {
		return false
	}
	_, err := d.Token()
	return err == io.EOF
}

// ObjectFields iterates over the members of a JSON object in source order.
func ObjectFields(raw json.RawMessage) iter.Seq2[string, json.RawMessage] {
	return func(yield func(string, json.RawMessage) bool) {
		d := json.NewDecoder(bytes.NewReader(raw))
		if tok, _ := d.Token(); tok != json.Delim('{') {
			return
		}
		for d.More() {
			tok, err := d.Token()
			key, ok := tok.(string)
			var value json.RawMessage
			if err != nil || !ok || d.Decode(&value) != nil || !yield(key, value) {
				return
			}
		}
	}
}
