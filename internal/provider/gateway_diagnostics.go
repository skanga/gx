package provider

import (
	"bytes"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
)

// Decode only structural metadata on rejected requests. In particular, avoid
// copying large image strings, tool arguments and tool schemas into a trace.
type gatewayContentShape string

func (s *gatewayContentShape) UnmarshalJSON(raw []byte) error {
	switch raw[0] {
	case '"':
		*s = "string"
	case '[':
		var parts []struct{}
		if err := json.Unmarshal(raw, &parts); err != nil {
			return err
		}
		*s = gatewayContentShape(fmt.Sprintf("array parts=%d", len(parts)))
	default:
		*s = "other"
	}
	return nil
}

func gatewayRequestShape(body []byte) string {
	var req struct {
		Prompt []struct {
			Role    string
			Content gatewayContentShape
		}
		Tools           []struct{}
		ToolChoice      struct{ Type string }
		ProviderOptions map[string]struct{}
	}
	if len(body) == 0 || json.Unmarshal(body, &req) != nil {
		return ""
	}
	var out strings.Builder
	fmt.Fprintf(&out, "bytes=%d prompt_count=%d", len(body), len(req.Prompt))
	for i, p := range req.Prompt[:min(12, len(req.Prompt))] {
		switch p.Role {
		case "user", "assistant", "system", "tool":
		default:
			p.Role = "other"
		}
		fmt.Fprintf(&out, " prompt.%d role=%s content=%s", i, p.Role, p.Content)
	}
	if n := len(req.Prompt) - 12; n > 0 {
		fmt.Fprintf(&out, " prompt_omitted=%d", n)
	}
	if req.Tools != nil {
		fmt.Fprintf(&out, " tools=array tools_count=%d", len(req.Tools))
	}
	switch req.ToolChoice.Type {
	case "none", "auto", "required", "tool":
		fmt.Fprintf(&out, " toolChoice=%s", req.ToolChoice.Type)
	}
	if req.ProviderOptions != nil {
		fmt.Fprintf(&out, " providerOptions=object providerOptions_count=%d", len(req.ProviderOptions))
	}
	return out.String()[:min(512, out.Len())]
}

// A remote error can echo arbitrary user data. Only publish known schema
// fields, array indexes and type names, never arbitrary error tokens.
var schemaIndex = regexp.MustCompile(`^[0-9]{1,9}$`)
var schemaType = regexp.MustCompile(`^(string|array|object|number|integer|boolean|null|undefined|enum|literal)$`)

func schemaPath(v any, depth int) string {
	if depth >= 16 {
		return ""
	}
	switch x := v.(type) {
	case map[string]any:
		if path, ok := x["path"]; ok {
			return schemaPath(path, depth+1)
		}
		return schemaPath(x["param"], depth+1)
	case []any:
		var parts []string
		for _, item := range x {
			part := schemaPath(item, depth+1)
			if part == "" {
				return ""
			}
			parts = append(parts, part)
			if len(parts) > 32 {
				return ""
			}
		}
		return strings.Join(parts, ".")
	case json.Number:
		if schemaIndex.MatchString(string(x)) {
			return string(x)
		}
	case string:
		for _, part := range strings.Split(x, ".") {
			switch part {
			case "prompt", "role", "content", "type", "text", "tools", "toolChoice", "name", "input", "inputSchema", "output", "toolCallId", "toolName", "providerOptions", "maxOutputTokens", "reasoning", "description", "properties", "items", "required", "data", "mediaType":
			default:
				if !schemaIndex.MatchString(part) {
					return ""
				}
			}
		}
		return x
	}
	return ""
}

func gatewaySchema(body []byte) string {
	var payload struct {
		Error struct {
			Param                       any
			Message, Expected, Received string
		}
	}
	if !json.Valid(body) {
		return ""
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	if dec.Decode(&payload) != nil {
		return ""
	}
	e := payload.Error
	var fields []string
	if path := schemaPath(e.Param, 0); path != "" {
		fields = append(fields, "path="+path)
	}
	for _, field := range []struct{ label, value string }{{"expected", e.Expected}, {"received", e.Received}} {
		kind := field.value
		if kind == "" {
			_, rest, ok := strings.Cut(e.Message, field.label+" ")
			if !ok {
				continue
			}
			kind = strings.TrimLeft(rest, " '\"`")
			if i := strings.IndexAny(kind, " ,.;'\"`\n"); i >= 0 {
				kind = kind[:i]
			}
		}
		if schemaType.MatchString(kind) {
			fields = append(fields, field.label+"="+kind)
		}
	}
	summary := strings.Join(fields, " ")
	return summary[:min(len(summary), 160)]
}
