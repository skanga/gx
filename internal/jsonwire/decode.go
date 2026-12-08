package jsonwire

import (
	"encoding/json"
	"io"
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
