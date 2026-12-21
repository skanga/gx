package workspace

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	"gx/internal/jsonwire"
	"gx/internal/model"
)

// fx checks the native tool's argument contract before checking runtime availability.
func validateSearchArguments(raw string) error {
	if !jsonwire.Valid([]byte(raw)) {
		return errors.New("web_search arguments must be valid JSON")
	}
	dec := json.NewDecoder(strings.NewReader(raw))
	first, _ := dec.Token()
	if first != json.Delim('{') {
		return errors.New("web_search arguments must be an object")
	}
	fields := map[string]json.RawMessage{}
	var unsupported *string
	for dec.More() {
		token, _ := dec.Token()
		name := token.(string)
		if _, exists := fields[name]; exists {
			return errors.New("web_search arguments must be valid JSON")
		}
		var value json.RawMessage
		if err := dec.Decode(&value); err != nil {
			return errors.New("web_search arguments must be valid JSON")
		}
		fields[name] = value
		if unsupported == nil && name != "query" && name != "allowed_domains" && name != "blocked_domains" {
			unsupported = &name
		}
	}
	if unsupported != nil {
		return fmt.Errorf(`web_search field "%s" is not supported`, model.ContextScalar(*unsupported))
	}
	q, ok := fields["query"]
	if !ok {
		return errors.New(`web_search field "query" is required`)
	}
	var query string
	if q[0] != '"' || json.Unmarshal(q, &query) != nil {
		return errors.New(`web_search field "query" must be a string`)
	}
	if utf8.RuneCountInString(query) < 2 {
		return errors.New(`web_search field "query" must contain at least two characters`)
	}
	hasFilter := false
	for _, name := range []string{"allowed_domains", "blocked_domains"} {
		value, ok := fields[name]
		if !ok {
			continue
		}
		var items []json.RawMessage
		if value[0] != '[' || json.Unmarshal(value, &items) != nil {
			return fmt.Errorf("web_search field %q must be an array of strings", name)
		}
		for i, item := range items {
			if item[0] != '"' {
				return fmt.Errorf("web_search field %q item %d must be a string", name, i)
			}
		}
		if len(items) > 0 {
			if hasFilter {
				return errors.New("web_search accepts only one non-empty domain filter")
			}
			hasFilter = true
		}
	}
	return nil
}
