package mcp

import (
	"encoding/json"
	"errors"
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

func (r *Runtime) schemaLimit() (int, string) {
	if r.SchemaLimitSource == "" {
		return 64 << 10, "compiled default"
	}
	return r.SchemaBytes, r.SchemaLimitSource
}

// Search rows carry an input schema. Opening or running the tool selects
// the entire function definition, including its name and description.
func (r *Runtime) SearchRow(m Match) Match {
	limit, _ := r.schemaLimit()
	if len(m.Arguments) > limit {
		m.Arguments = nil
		m.OpenForArguments = true
		return m
	}
	selected := r.Selected(m)
	if _, err := r.selectedSchema(selected); err != nil {
		return m
	}
	return selected
}

func (r *Runtime) selectedSchema(m Match) (string, error) {
	var schema strings.Builder
	encoder := json.NewEncoder(&schema)
	encoder.SetEscapeHTML(false)
	err := encoder.Encode(struct {
		Type        string          `json:"type"`
		Name        string          `json:"name"`
		Description string          `json:"description"`
		InputSchema json.RawMessage `json:"inputSchema"`
	}{"function", m.Name, m.Description, m.Arguments})
	if err != nil {
		return "", err
	}
	definition := strings.TrimSuffix(schema.String(), "\n")
	limit, source := r.schemaLimit()
	if len(definition) > limit {
		rejection, _ := json.Marshal(map[string]any{"context_limit_rejection": map[string]any{
			"name": "mcp_selected_schema_bytes", "tool": m.Name, "action": "rejected",
			"observed_bytes": len(definition), "effective_bytes": limit, "source": source,
			"override": "--context-limit mcp_selected_schema_bytes=BYTES|off",
		}})
		return "", errors.New(string(rejection))
	}
	return definition, nil
}
