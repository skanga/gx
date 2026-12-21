package mcp

import (
	"bytes"
	"encoding/json"
	"strings"

	"gx/internal/model"
)

const (
	unusableTool  = "a definition can't be used"
	toolOverLimit = "a limit on size or nesting is passed"
	titleLimit    = 4096
)

func parseTool(raw json.RawMessage, seen map[string]bool) (Tool, string) {
	fields, err := object(raw)
	if err == errDuplicate {
		return Tool{}, errDuplicate.Error()
	}
	if err != nil {
		return Tool{}, unusableTool
	}
	var t Tool
	t.schema = fields["inputSchema"]
	if json.Unmarshal(fields["name"], &t.Name) != nil || t.Name == "" || len(t.schema) == 0 || t.schema[0] != '{' {
		return Tool{}, "a name or schema is missing"
	}
	if bytes.ContainsRune(fields["name"], '\\') {
		return Tool{}, "a name is written with an escape"
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	value, reason := decodeToolValue(decoder, 0)
	if reason != "" {
		return Tool{}, reason
	}
	def := value.(map[string]any)
	if len(t.Name) > 256 || !optionalText(def, "description", 64<<10) || !optionalText(def, "title", titleLimit) {
		return Tool{}, unusableTool
	}
	for _, key := range []string{"inputSchema", "outputSchema"} {
		value, present := def[key]
		if !present {
			continue
		}
		schema, ok := value.(map[string]any)
		if !ok || (key == "inputSchema" && schema["type"] != "object") {
			return Tool{}, unusableTool
		}
		if dialect, present := schema["$schema"]; present {
			uri, _ := dialect.(string)
			switch strings.TrimRight(uri, "#") {
			case "https://json-schema.org/draft/2020-12/schema", "http://json-schema.org/draft-07/schema":
			default:
				return Tool{}, unusableTool
			}
		}
		remaining := 4096
		if !withinSchemaBounds(schema, 0, &remaining) {
			return Tool{}, toolOverLimit
		}
	}
	if icons, present := def["icons"]; present && !validToolIcons(icons) {
		return Tool{}, unusableTool
	}
	if value, present := def["annotations"]; present {
		annotations, ok := value.(map[string]any)
		if !ok || !optionalText(annotations, "title", titleLimit) {
			return Tool{}, unusableTool
		}
		for _, key := range []string{"readOnlyHint", "destructiveHint", "idempotentHint", "openWorldHint"} {
			if v, present := annotations[key]; present {
				if _, ok := v.(bool); !ok {
					return Tool{}, unusableTool
				}
			}
		}
	}
	if value, present := def["_meta"]; present {
		if _, ok := value.(map[string]any); !ok {
			return Tool{}, unusableTool
		}
	}
	for _, key := range []string{"inputSchema", "outputSchema", "icons", "annotations", "_meta"} {
		limit := 128 << 10
		if key == "inputSchema" || key == "outputSchema" {
			limit = 256 << 10
		}
		if len(fields[key]) > limit {
			var compact bytes.Buffer
			encoder := json.NewEncoder(&compact)
			encoder.SetEscapeHTML(false)
			if encoder.Encode(def[key]) != nil || compact.Len()-1 > limit {
				return Tool{}, toolOverLimit
			}
		}
	}
	if seen[t.Name] {
		return Tool{}, "a name is used by two tools"
	}
	description, _ := def["description"].(string)
	var compact bytes.Buffer
	if err := json.Compact(&compact, t.schema); err != nil {
		return Tool{}, unusableTool
	}
	t.schema = compact.Bytes()
	t.title, _ = def["title"].(string)
	t.displayTitle = model.MCPDisplayTitle(t.title)
	if t.displayTitle == "" {
		annotations, _ := def["annotations"].(map[string]any)
		title, _ := annotations["title"].(string)
		t.displayTitle = model.MCPDisplayTitle(title)
	}
	t.fullDescription = description
	first, _, _ := strings.Cut(description, "\n")
	t.Description = strings.Trim(first, " \t\v\f\r")
	seen[t.Name] = true
	return t, ""
}

func optionalText(obj map[string]any, key string, limit int) bool {
	v, present := obj[key]
	s, ok := v.(string)
	return !present || (ok && len(s) <= limit)
}

func validToolIcons(value any) bool {
	icons, ok := value.([]any)
	if !ok || len(icons) > 16 {
		return false
	}
	for _, item := range icons {
		icon, ok := item.(map[string]any)
		src, hasSrc := icon["src"].(string)
		if !ok || !hasSrc || len(src) > 1<<20 || !optionalText(icon, "mimeType", titleLimit) {
			return false
		}
		if theme, present := icon["theme"]; present && theme != "dark" && theme != "light" {
			return false
		}
		if value, present := icon["sizes"]; present {
			sizes, ok := value.([]any)
			if !ok || len(sizes) > 16 {
				return false
			}
			for _, size := range sizes {
				if s, ok := size.(string); !ok || len(s) > titleLimit {
					return false
				}
			}
		}
	}
	return true
}

// Read each value once, checking nesting before descent. Repeated fields
// inside schemas and metadata make the whole definition unusable.
func decodeToolValue(decoder *json.Decoder, depth int) (any, string) {
	token, err := decoder.Token()
	if err != nil {
		return nil, unusableTool
	}
	delimiter, collection := token.(json.Delim)
	if !collection {
		return token, ""
	}
	if depth >= 128 {
		return nil, toolOverLimit
	}
	var value any
	switch delimiter {
	case '{':
		fields := make(map[string]any)
		for decoder.More() {
			key, err := decoder.Token()
			if err != nil {
				return nil, unusableTool
			}
			name := key.(string)
			if _, duplicate := fields[name]; duplicate {
				return nil, unusableTool
			}
			child, reason := decodeToolValue(decoder, depth+1)
			if reason != "" {
				return nil, reason
			}
			fields[name] = child
		}
		value = fields
	case '[':
		items := []any{}
		for decoder.More() {
			child, reason := decodeToolValue(decoder, depth+1)
			if reason != "" {
				return nil, reason
			}
			items = append(items, child)
		}
		value = items
	default:
		return nil, unusableTool
	}
	if _, err := decoder.Token(); err != nil {
		return nil, unusableTool
	}
	return value, ""
}

func withinSchemaBounds(value any, depth int, remaining *int) bool {
	if depth > 64 || *remaining == 0 {
		return false
	}
	*remaining--
	switch v := value.(type) {
	case map[string]any:
		for _, child := range v {
			if !withinSchemaBounds(child, depth+1, remaining) {
				return false
			}
		}
	case []any:
		for _, child := range v {
			if !withinSchemaBounds(child, depth+1, remaining) {
				return false
			}
		}
	}
	return true
}
