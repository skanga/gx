package mcp

import (
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
)

func exceedsDepth(text string, limit int) bool {
	depth := 0
	quoted, escaped := false, false
	for i := 0; i < len(text); i++ {
		c := text[i]
		if quoted {
			if escaped {
				escaped = false
			} else if c == '\\' {
				escaped = true
			} else if c == '"' {
				quoted = false
			}
			continue
		}
		switch c {
		case '"':
			quoted = true
		case '[', '{':
			depth++
			if depth > limit {
				return true
			}
		case ']', '}':
			depth--
		}
	}
	return false
}

func CommandSummary(text string) string {
	if text == "" {
		return "wrote 0 bytes"
	}
	if exceedsDepth(text, 128) {
		return fmt.Sprintf("wrote %d bytes, nested more than 128 levels deep", len(text))
	}
	raw := json.RawMessage(strings.TrimSpace(text))
	if !json.Valid(raw) {
		lines := strings.Count(text, "\n")
		if !strings.HasSuffix(text, "\n") {
			lines++
		}
		return fmt.Sprintf("wrote %d bytes of text in %d lines", len(text), lines)
	}
	var b strings.Builder
	writeShape(&b, raw, 0, nil)
	shape := b.String()
	if len(shape) > 1500 {
		shape = utf8Prefix(shape, 1500) + "…"
	}
	return fmt.Sprintf("wrote %d bytes of JSON: %s", len(text), CommandDiagnostic(shape))
}

type valueHints struct {
	values  []string
	seen    int
	invalid bool
}

func repeatedFields(items []json.RawMessage) map[string]*valueHints {
	if len(items) < 2 || items[0][0] != '{' {
		return nil
	}
	first, _ := members(items[0])
	hints := map[string]*valueHints{}
	for _, f := range first {
		hints[f.name] = &valueHints{}
	}
	for _, raw := range items {
		if raw[0] != '{' {
			continue
		}
		fields, _ := members(raw)
		for _, f := range fields {
			h := hints[f.name]
			if h == nil || h.invalid || string(f.raw) == "null" {
				continue
			}
			var s string
			if len(f.raw) > 32*6+2 || json.Unmarshal(f.raw, &s) != nil || len(s) > 32 {
				h.invalid = true
				continue
			}
			h.seen++
			if !slices.Contains(h.values, s) {
				h.values = append(h.values, s)
				h.invalid = len(h.values) > 8
			}
		}
	}
	return hints
}

func writeShape(out *strings.Builder, raw json.RawMessage, depth int, hints map[string]*valueHints) {
	if out.Len() > 1500 {
		return
	}
	if depth >= 8 {
		out.WriteString("…")
		return
	}
	switch raw[0] {
	case 'n':
		out.WriteString("null")
	case 't', 'f':
		out.WriteString("boolean")
	case '"':
		out.WriteString("string")
	case '[':
		var items []json.RawMessage
		json.Unmarshal(raw, &items)
		if len(items) == 0 {
			out.WriteString("[]")
			return
		}
		fmt.Fprintf(out, "[%d × ", len(items))
		writeShape(out, items[0], depth+1, repeatedFields(items))
		out.WriteByte(']')
	case '{':
		fields, _ := members(raw)
		out.WriteByte('{')
		for i, f := range fields {
			if out.Len() > 1500 {
				return
			}
			if i != 0 {
				out.WriteString(", ")
			}
			key := f.name
			if key == "" || strings.ContainsAny(key, "\"\\,:{}[]|") || strings.IndexFunc(key, func(r rune) bool { return r < 32 || r == 127 }) >= 0 {
				key = strconv.Quote(key)
			}
			out.WriteString(key)
			h := hints[f.name]
			if h != nil && !h.invalid && h.seen > len(h.values) {
				out.WriteString(": ")
				for i, value := range h.values {
					if i != 0 {
						out.WriteByte('|')
					}
					q, _ := json.Marshal(value)
					out.Write(q)
				}
			} else if depth < 2 {
				out.WriteString(": ")
				writeShape(out, f.raw, depth+1, nil)
			}
		}
		out.WriteByte('}')
	default:
		out.WriteString("number")
	}
}
