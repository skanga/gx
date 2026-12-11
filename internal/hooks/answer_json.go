package hooks

import (
	"encoding/json"
	"strconv"
	"strings"
)

// Render a previously validated hook value in field order. Hook output can be
// returned to a tool as text, so its number and string spelling is observable.
func renderHookValue(raw json.RawMessage) string {
	var out strings.Builder
	out.Grow(len(raw))
	for i := 0; i < len(raw); {
		c := raw[i]
		switch c {
		case ' ', '\t', '\n', '\r':
			i++
		case '"':
			start := i
			i++
			escaped := false
			for raw[i] != '"' {
				if raw[i] == '\\' {
					escaped = true
					i++
				}
				i++
			}
			i++
			if !escaped {
				out.Write(raw[start:i])
				continue
			}
			var value string
			_ = json.Unmarshal(raw[start:i], &value)
			quoteHookString(&out, value)
		default:
			if c != '-' && (c < '0' || c > '9') {
				out.WriteByte(c)
				i++
				continue
			}
			start := i
			for i < len(raw) && strings.ContainsRune("0123456789eE+-.", rune(raw[i])) {
				i++
			}
			number := string(raw[start:i])
			if strings.ContainsAny(number, ".eE") {
				if value, err := strconv.ParseFloat(number, 64); err == nil {
					number = strconv.FormatFloat(value, 'f', -1, 64)
				}
			}
			out.WriteString(number)
		}
	}
	return out.String()
}

func quoteHookString(out *strings.Builder, value string) {
	const hex = "0123456789abcdef"
	out.WriteByte('"')
	for i := 0; i < len(value); i++ {
		c := value[i]
		switch c {
		case '"', '\\':
			out.WriteByte('\\')
			out.WriteByte(c)
		case '\n':
			out.WriteString(`\n`)
		case '\r':
			out.WriteString(`\r`)
		case '\t':
			out.WriteString(`\t`)
		case '\b':
			out.WriteString(`\b`)
		case '\f':
			out.WriteString(`\f`)
		default:
			if c < 0x20 {
				out.WriteString(`\u00`)
				out.WriteByte(hex[c>>4])
				out.WriteByte(hex[c&15])
			} else {
				out.WriteByte(c)
			}
		}
	}
	out.WriteByte('"')
}
