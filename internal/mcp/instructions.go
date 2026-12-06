package mcp

import (
	"encoding/json"
	"fmt"
	"strings"
	"unicode/utf8"
)

const defaultInstructionBytes = 2 << 10

func (c *rpcClient) keepInstructions(result map[string]json.RawMessage) {
	var instructions *string
	if err := json.Unmarshal(result["instructions"], &instructions); err != nil {
		instructions = nil
	}
	c.instructions = instructions
}

func utf8Prefix(s string, limit int) string {
	if len(s) <= limit {
		return s
	}
	for limit > 0 && !utf8.RuneStart(s[limit]) {
		limit--
	}
	return s[:limit]
}

// Model-facing description fields occupy one scalar in fx's context format.
func modelScalar(s string) string {
	var b strings.Builder
	for _, c := range s {
		switch c {
		case '&':
			b.WriteString("&amp;")
		case '<':
			b.WriteString("&lt;")
		case '>':
			b.WriteString("&gt;")
		case '"':
			b.WriteString("&quot;")
		default:
			if c < 32 || c == 127 || c == 0x85 || c == 0x2028 || c == 0x2029 {
				fmt.Fprintf(&b, "&#x%02x;", c)
			} else {
				b.WriteRune(c)
			}
		}
	}
	return b.String()
}

// Selected returns the description exposed alongside a selected argument schema.
func (r *Runtime) Selected(m Match) Match {
	desc := m.fullDescription
	if desc == "" {
		desc = m.Description
	}
	c := r.connections[m.Server]
	if c == nil || c.instructions == nil {
		m.Description = modelScalar(desc)
		return m
	}
	limit, source := r.InstructionBytes, r.InstructionLimitSource
	if source == "" {
		limit, source = defaultInstructionBytes, "compiled default"
	}
	text := *c.instructions
	prefix := utf8Prefix(text, limit)
	marker := ""
	if len(prefix) < len(text) {
		if pos := strings.LastIndexByte(prefix, '\n'); pos >= 0 {
			prefix = prefix[:pos+1]
		}
		marker = fmt.Sprintf("\n<context_limit name=\"mcp_server_instructions_bytes\" action=\"truncated\" observed_bytes=\"%d\" effective_bytes=\"%d\" source=\"%s\" override=\"--context-limit mcp_server_instructions_bytes=BYTES|off\" />", len(text), limit, source)
	}
	m.Description = modelScalar(strings.TrimRight(desc, " \t\r\n\v\f")) + "\n\nServer instructions: " + modelScalar(prefix) + marker
	return m
}
