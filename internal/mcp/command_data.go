package mcp

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"unicode/utf8"
)

var ErrCommandTool = errors.New("MCP tool returned an error")

func ValidateCommandArguments(args string) error {
	d := json.NewDecoder(strings.NewReader(args))
	d.UseNumber()
	value, why := decodeToolValue(d, 0)
	if why == toolOverLimit {
		return errors.New("the arguments nest deeper than 128 levels.")
	}
	if _, ok := value.(map[string]any); !ok || why != "" || !utf8.ValidString(args) {
		return errors.New("the arguments must be one JSON object")
	}
	if _, err := d.Token(); err != io.EOF {
		return errors.New("the arguments must be one JSON object")
	}
	return nil
}

func (r *Runtime) ResolveCommandTool(name string) error {
	if !strings.HasPrefix(name, "mcp_") || !validName.MatchString(name) || r.hidden(name) {
		return fmt.Errorf("No MCP tool named %s is available to this agent.", inline(name, 256))
	}
	_, err := r.find(name)
	return err
}

func commandLine(text string) string {
	if strings.ContainsRune(text, 0) {
		text = fmt.Sprintf("binary or non-utf8 tool output omitted (%d bytes)", len(text))
	}
	if strings.HasSuffix(text, "\n") {
		return text
	}
	return text + "\n"
}

func commandData(result map[string]json.RawMessage) (string, error) {
	if kind := result["resultType"]; kind != nil && string(kind) != `"complete"` {
		return "", errors.New("MCP tool did not return a complete result")
	}
	var outcome error
	switch string(result["isError"]) {
	case "", "false":
	case "true":
		outcome = ErrCommandTool
	default:
		return "", errors.New("MCP tool result isError must be a boolean")
	}
	var items []map[string]json.RawMessage
	if json.Unmarshal(result["content"], &items) != nil || items == nil {
		return "", errors.New("MCP tool result must contain a content array")
	}
	var texts strings.Builder
	for _, item := range items {
		var kind string
		if json.Unmarshal(item["type"], &kind) != nil || kind == "" {
			return "", errors.New("invalid MCP content item")
		}
		switch kind {
		case "text":
			var text string
			if json.Unmarshal(item["text"], &text) != nil || string(item["text"]) == "null" {
				return "", errors.New("invalid MCP text item")
			}
			texts.WriteString(commandLine(text))
		case "image", "audio":
			delete(item, "data")
			item["delivery"], _ = json.Marshal(kind + " content")
		}
	}
	structured := result["structuredContent"]
	if len(structured) > 0 && string(structured) != "null" && len(structured)+len(result["content"]) < 16<<20 {
		if fields, err := members(structured); err == nil && len(fields) == 1 && fields[0].name == "result" && len(fields[0].raw) > 0 && fields[0].raw[0] == '"' {
			var value string
			if json.Unmarshal(fields[0].raw, &value) == nil {
				return commandLine(value), outcome
			}
		}
		var compact bytes.Buffer
		if err := json.Compact(&compact, structured); err != nil {
			return "", err
		}
		return compact.String() + "\n", outcome
	}
	if texts.Len() > 0 {
		return texts.String(), outcome
	}
	raw, err := json.Marshal(struct {
		Content []map[string]json.RawMessage `json:"content"`
		Failed  bool                         `json:"isError"`
	}{items, outcome != nil})
	if err != nil {
		return "", err
	}
	return string(raw) + "\n", outcome
}

// Error output can go directly to a terminal. Preserve lines while making
// control characters visible, including a lone carriage return.
func CommandDiagnostic(text string) string {
	text = strings.TrimSuffix(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	var out strings.Builder
	for _, r := range text {
		switch {
		case r == '\n':
			out.WriteRune(r)
		case r < 32 || r == 127:
			fmt.Fprintf(&out, "\\x%02x", r)
		case r >= 0x80 && r <= 0x9f, r >= 0x200b && r <= 0x200f, r >= 0x2028 && r <= 0x202e, r >= 0x2060 && r <= 0x206f, r == 0xfeff:
			fmt.Fprintf(&out, "\\u{%04x}", r)
		default:
			out.WriteRune(r)
		}
	}
	return out.String()
}
