package mcp

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
)

type projection struct {
	name string
	path []string
}

var errProjectionLimit = errors.New(toolOverLimit)
var errProjection = errors.New("an x-mcp-header is not valid")

func toolProjections(schema json.RawMessage) ([]projection, error) {
	var root any
	dec := json.NewDecoder(bytes.NewReader(schema))
	dec.UseNumber()
	if err := dec.Decode(&root); err != nil {
		return nil, err
	}
	var fields []projection
	seen := map[string]bool{}
	var walk func(any, []string, bool) error
	walk = func(node any, path []string, reachable bool) error {
		switch v := node.(type) {
		case map[string]any:
			if reachable && len(path) > 8 {
				return errProjectionLimit
			}
			if annotation, ok := v["x-mcp-header"]; ok {
				name, ok := annotation.(string)
				kind, _ := v["type"].(string)
				key := strings.ToLower(name)
				if !ok || !headerToken.MatchString(name) || !reachable || len(path) == 0 || seen[key] || !slices.Contains([]string{"integer", "boolean", "string"}, kind) {
					return errProjection
				}
				if len(fields) >= 32 {
					return errProjectionLimit
				}
				seen[key] = true
				fields = append(fields, projection{name, slices.Clone(path)})
			}
			for k, child := range v {
				if props, ok := child.(map[string]any); ok && k == "properties" && reachable {
					for name, prop := range props {
						if err := walk(prop, append(path, name), true); err != nil {
							return err
						}
					}
				} else if err := walk(child, nil, false); err != nil {
					return err
				}
			}
		case []any:
			for _, child := range v {
				if err := walk(child, nil, false); err != nil {
					return err
				}
			}
		}
		return nil
	}
	err := walk(root, nil, true)
	return fields, err
}

func encodeHeaderValue(value string) string {
	if strings.Trim(value, " ") != value || strings.IndexFunc(value, func(c rune) bool { return c < 32 || c > 126 }) >= 0 || (strings.HasPrefix(value, "=?base64?") && strings.HasSuffix(value, "?=")) {
		return "=?base64?" + base64.StdEncoding.EncodeToString([]byte(value)) + "?="
	}
	return value
}

func projectArguments(h http.Header, fields []projection, args json.RawMessage) error {
	if len(fields) == 0 {
		return nil
	}
	var root map[string]any
	dec := json.NewDecoder(bytes.NewReader(args))
	dec.UseNumber()
	if err := dec.Decode(&root); err != nil {
		return err
	}
	for _, p := range fields {
		var v any = root
		for _, key := range p.path {
			obj, _ := v.(map[string]any)
			v = obj[key]
		}
		var text string
		switch value := v.(type) {
		case string:
			text = value
		case json.Number:
			text = value.String()
		case bool:
			if value {
				text = "true"
			} else {
				text = "false"
			}
		default:
			continue
		}
		h.Set("Mcp-Param-"+p.name, encodeHeaderValue(text))
	}
	return nil
}
