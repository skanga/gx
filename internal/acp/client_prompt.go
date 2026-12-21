package acp

import (
	"encoding/json"
	"errors"
	"strings"

	"gx/internal/session"
)

func clientInstructions(standard, extension, mode json.RawMessage) (string, error) {
	if standard != nil && extension != nil {
		return "", errors.New("Send systemPrompt or _meta.fx.systemPrompt, not both")
	}
	if standard == nil {
		standard = extension
	}
	if mode != nil {
		if standard == nil {
			return "", errors.New("systemPromptMode requires systemPrompt")
		}
		var name string
		if json.Unmarshal(mode, &name) != nil || name != "append" {
			return "", errors.New(`systemPromptMode supports only "append"`)
		}
	}
	if standard == nil {
		return "", nil
	}
	var blocks []json.RawMessage
	if json.Unmarshal(standard, &blocks) != nil || blocks == nil {
		return "", errors.New("systemPrompt must be an array of content blocks")
	}
	if len(blocks) == 0 {
		return "", errors.New("systemPrompt must contain at least one content block")
	}
	var text strings.Builder
	for i, raw := range blocks {
		// ACP field names are case-sensitive. Unknown extension fields
		// must not override the instruction text.
		var fields map[string]json.RawMessage
		var kind string
		if json.Unmarshal(raw, &fields) != nil || json.Unmarshal(fields["type"], &kind) != nil ||
			kind != "text" || len(fields["text"]) == 0 || fields["text"][0] != '"' {
			return "", errors.New("systemPrompt supports text content blocks only")
		}
		value, ok := session.DecodeClientText(fields["text"])
		if !ok {
			return "", errors.New("systemPrompt text must be valid UTF-8 without NUL bytes")
		}
		if i > 0 {
			text.WriteString("\n\n")
		}
		if len(value) > session.MaxClientPromptBytes-text.Len() {
			return "", errors.New("systemPrompt exceeds the 64 KiB limit")
		}
		text.WriteString(value)
	}
	if strings.Trim(text.String(), " \t\r\n") == "" {
		return "", errors.New("systemPrompt text cannot be empty")
	}
	return text.String(), nil
}

func composeInstructions(host, prompt string) string {
	if prompt == "" {
		return host
	}
	if host != "" {
		host += "\n\n"
	}
	return host + "<client_instructions>\n" + prompt + "\n</client_instructions>"
}
