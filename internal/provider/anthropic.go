package provider

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"

	"gx/internal/model"
)

func (c *Client) anthropic() bool {
	return c.Connection != nil && c.Connection.Protocol == "anthropic-messages"
}

// Bind signed thinking to the configured route and credential slots without storing secrets.
func (c *Client) connectionBinding() string {
	p := c.Connection
	data, _ := json.Marshal([]any{p.Name, p.Protocol, p.BaseURL, p.Sends, p.Command})
	return fmt.Sprintf("%x", sha256.Sum256(data))
}

// Reject ambiguous objects and excessive nesting before decoding events or replaying tool inputs.
func validAnthropicJSON(raw string) bool {
	return validJSONWithinDepth(raw, 64)
}

func validJSONWithinDepth(raw string, maxDepth int) bool {
	d := json.NewDecoder(strings.NewReader(raw))
	d.UseNumber()
	var visit func(int) bool
	visit = func(depth int) bool {
		t, err := d.Token()
		if err != nil {
			return false
		}
		open, ok := t.(json.Delim)
		if !ok {
			return true
		}
		if depth >= maxDepth || (open != '{' && open != '[') {
			return false
		}
		var seen map[string]bool
		if open == '{' {
			seen = make(map[string]bool)
		}
		for d.More() {
			if seen != nil {
				key, err := d.Token()
				k, ok := key.(string)
				if err != nil || !ok || seen[k] {
					return false
				}
				seen[k] = true
			}
			if !visit(depth + 1) {
				return false
			}
		}
		_, err = d.Token()
		return err == nil
	}
	if !visit(0) {
		return false
	}
	_, err := d.Token()
	return err == io.EOF
}

type anthropicTurn struct {
	Role    string   `json:"role"`
	Content []object `json:"content"`
}

func anthropicContent(m model.Message) []object {
	var blocks []object
	if m.Content != "" {
		blocks = append(blocks, object{"type": "text", "text": m.Content})
	}
	for _, im := range m.Images {
		blocks = append(blocks, object{"type": "image", "source": object{"type": "base64", "media_type": im.MediaType, "data": im.Base64}})
	}
	return blocks
}

func (c *Client) anthropicBody(name string, history []model.Message, tools []model.Tool) (object, error) {
	var system []string
	messages := []anthropicTurn{}
	pending := map[string]bool{}
	for _, m := range history {
		role := m.Role
		var blocks []object
		if role != "tool" && len(pending) > 0 {
			return nil, errors.New("missing Anthropic tool results")
		}
		switch role {
		case "developer", "system":
			if m.Content != "" {
				system = append(system, m.Content)
			}
			continue
		case "user":
			blocks = anthropicContent(m)
		case "assistant":
			if replay := m.Anthropic; replay != nil && replay.Model == name && replay.Connection == c.connectionBinding() {
				for _, b := range replay.Blocks {
					if b.Redacted {
						blocks = append(blocks, object{"type": "redacted_thinking", "data": b.Text})
					} else {
						blocks = append(blocks, object{"type": "thinking", "thinking": b.Text, "signature": b.Signature})
					}
				}
			}
			if m.Content != "" {
				blocks = append(blocks, object{"type": "text", "text": m.Content})
			}
			for _, call := range m.Calls {
				args := strings.TrimSpace(call.Arguments)
				if !functionToolName.MatchString(call.Name) || len(args) > 1<<20 || call.ID == "" || pending[call.ID] || !strings.HasPrefix(args, "{") || !validAnthropicJSON(args) {
					return nil, errors.New("invalid Anthropic tool history")
				}
				pending[call.ID] = true
				blocks = append(blocks, object{"type": "tool_use", "id": call.ID, "name": call.Name, "input": json.RawMessage(args)})
			}
		case "tool":
			if !pending[m.ToolCallID] {
				return nil, errors.New("unmatched Anthropic tool result")
			}
			delete(pending, m.ToolCallID)
			role = "user"
			b := object{"type": "tool_result", "tool_use_id": m.ToolCallID, "content": m.Content}
			if m.ToolFailed {
				b["is_error"] = true
			}
			if len(m.Images) > 0 {
				b["content"] = anthropicContent(m)
			}
			blocks = []object{b}
		default:
			return nil, errors.New("unknown Anthropic message role")
		}
		if len(blocks) == 0 {
			continue
		}
		if len(messages) == 0 && role != "user" {
			return nil, errors.New("Anthropic conversation must begin with a user turn")
		}
		if len(messages) == 0 || role != messages[len(messages)-1].Role {
			messages = append(messages, anthropicTurn{Role: role})
		}
		last := &messages[len(messages)-1]
		last.Content = append(last.Content, blocks...)
	}
	if len(pending) > 0 {
		return nil, errors.New("missing Anthropic tool results")
	}
	body := object{"model": name, "stream": true, "max_tokens": 4096, "messages": messages}
	if len(system) > 0 {
		body["system"] = strings.Join(system, "\n\n")
	}
	if len(tools) > 0 {
		defs := make([]object, 0, len(tools))
		for _, t := range tools {
			defs = append(defs, object{"name": t.Name, "description": t.Description, "input_schema": t.Parameters})
		}
		body["tools"] = defs
	}
	return body, nil
}
