package provider

import (
	"crypto/sha256"
	"encoding/json"

	"fmt"
	"slices"

	"gx/internal/model"
)

func portableToolID(id string) bool {
	if len(id) == 0 || len(id) > 64 {
		return false
	}
	for i := range len(id) {
		b := id[i]
		if !(b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b >= '0' && b <= '9' || b == '-' || b == '_') {
			return false
		}
	}
	return true
}

func (c *Client) retainedReplay(m model.Message, name, binding string) bool {
	switch {
	case c.Protocol == "gateway":
		return m.Gateway != nil && (m.Gateway.Model == "" || m.Gateway.Model == name)
	case c.google():
		return m.Gemini != nil && m.Gemini.Model == name && len(m.Gemini.Thoughts) > 0
	case c.anthropic():
		return m.Anthropic != nil && m.Anthropic.Model == name && m.Anthropic.Connection == binding
	case c.responses():
		return m.Codex != nil && m.Codex.Model == name && m.Codex.EndpointHash == binding
	default:
		return chatReplayMatches(m, binding, name)
	}
}

func (c *Client) protectedToolCallError() error {
	if c.Protocol == "gateway" || c.responses() {
		return StreamDecodeError("ProtectedToolCallId")
	}
	return StreamDecodeError("InvalidToolCallId")
}

// Reserve all original IDs before assigning any alias. Opaque replay can refer
// to an ID implicitly, so a collision with its history cannot be renumbered.
func (c *Client) toolCallAliases(history []model.Message, name, binding string) (map[string]string, error) {
	needed := false
	for _, m := range history {
		switch m.Role {
		case "assistant":
			for _, call := range m.Calls {
				if call.ID == "" {
					return nil, StreamDecodeError("InvalidToolCallId")
				}
				needed = needed || !portableToolID(call.ID) || c.Protocol == "gateway" && call.GatewayRepeatOf != "" && !portableToolID(call.GatewayRepeatOf)
			}
		case "tool":
			if m.ToolCallID == "" {
				return nil, StreamDecodeError("InvalidToolCallId")
			}
			needed = needed || !portableToolID(m.ToolCallID)
		}
	}
	if !needed {
		return nil, nil
	}
	reserved := make(map[string]bool)
	protected := make(map[string]bool)
	var local []string
	opaque := false
	for _, m := range history {
		if m.Role == "tool" {
			reserved[m.ToolCallID] = true
			continue
		}
		if m.Role != "assistant" {
			continue
		}
		replay := c.retainedReplay(m, name, binding)
		opaque = opaque || replay
		if replay && c.Protocol == "gateway" {
			// Hosted calls live inside the saved Gateway parts, outside m.Calls.
			for _, raw := range m.Gateway.Parts {
				var part struct{ Type, ToolCallID string }
				if json.Unmarshal(raw, &part) != nil {
					return nil, errGatewayState
				}
				if part.Type == "tool-call" && part.ToolCallID != "" {
					reserved[part.ToolCallID], protected[part.ToolCallID] = true, true
				}
			}
		}
		if replay && !c.responses() && !c.google() && !c.anthropic() && c.Protocol != "gateway" {
			ids, _, err := replayChat(object{}, m, binding, name)
			if err != nil {
				return nil, err
			}
			for _, id := range ids {
				reserved[id], protected[id] = true, true
			}
		}
		for _, call := range m.Calls {
			id := call.ID
			reserved[id] = true
			if c.Protocol == "gateway" && call.GatewayRepeatOf != "" && call.GatewayRepeatOf != id {
				protected[id] = true // The result uses the prior call's ID in the Gateway body.
				id = call.GatewayRepeatOf
				reserved[id] = true
			}
			if replay || call.ProviderExecuted || call.HostedName != "" {
				protected[id] = true
			} else if !portableToolID(id) {
				local = append(local, id)
			}
		}
	}
	aliases := make(map[string]string)
	for _, id := range local {
		if protected[id] {
			return nil, c.protectedToolCallError()
		}
		if aliases[id] != "" {
			continue
		}
		digest := sha256.Sum256([]byte(id))
		prefix := fmt.Sprintf("fx_%x_", digest[:20])
		for n := 0; ; n++ {
			alias := fmt.Sprintf("%s%d", prefix, n)
			if !reserved[alias] {
				aliases[id] = alias
				reserved[alias] = true
				break
			}
			if opaque {
				return nil, c.protectedToolCallError()
			}
		}
	}
	for _, m := range history {
		if m.Role == "tool" && !portableToolID(m.ToolCallID) && !protected[m.ToolCallID] && aliases[m.ToolCallID] == "" {
			return nil, StreamDecodeError("InvalidToolCallId")
		}
	}
	return aliases, nil
}

// Reuse the provider's ID on the wire while retaining unique ledger IDs on disk.
func projectRepeatedCalls(history []model.Message, gateway bool) []model.Message {
	var repeats map[string]string
	for i, m := range history {
		cloned := false
		for j, call := range m.Calls {
			original := call.ImportedID
			if original == "" && !gateway {
				original = call.GatewayRepeatOf
			}
			if original == "" || call.ID == original {
				continue
			}
			if repeats == nil {
				repeats = make(map[string]string)
				history = slices.Clone(history)
			}
			if !cloned {
				cloned = true
				history[i] = m.Clone()
			}
			repeats[call.ID] = original
			history[i].Calls[j].ID = original
			if chat := history[i].Chat; chat != nil && len(chat.CallIDs) == len(m.Calls) && chat.CallIDs[j] == call.ID {
				chat.CallIDs[j] = original
			}
		}
		if id := repeats[m.ToolCallID]; m.Role == "tool" && id != "" {
			history[i].ToolCallID = id
		}
	}
	return history
}

func projectToolIDs(history []model.Message, aliases map[string]string) []model.Message {
	if len(aliases) == 0 {
		return history
	}
	projected := slices.Clone(history)
	for i, m := range projected {
		switch m.Role {
		case "assistant":
			cloned := false
			for j, call := range m.Calls {
				id, prior := aliases[call.ID], aliases[call.GatewayRepeatOf]
				if id == "" && prior == "" {
					continue
				}
				if !cloned {
					cloned = true
					projected[i].Calls = slices.Clone(m.Calls)
				}
				if id != "" {
					projected[i].Calls[j].ID = id
				}
				if prior != "" {
					projected[i].Calls[j].GatewayRepeatOf = prior
				}
			}
		case "tool":
			if id := aliases[m.ToolCallID]; id != "" {
				projected[i].ToolCallID = id
			}
		}
	}
	return projected
}

// A reply may echo an alias used in its input. That ID already belongs to
// earlier work and must not become the stored ID of a new local call.
func reserveReplyAliases(msg *model.Message, history []model.Message, aliases map[string]string) {
	if len(aliases) == 0 || len(msg.Calls) == 0 {
		return
	}
	taken := make(map[string]bool)
	aliasIDs := make(map[string]bool, len(aliases))
	for _, id := range aliases {
		aliasIDs[id] = true
		taken[id] = true
	}
	for _, m := range history {
		if m.Role == "tool" {
			taken[m.ToolCallID] = true
		}
		for _, c := range m.Calls {
			taken[c.ID] = true
		}
	}
	for _, c := range msg.Calls {
		taken[c.ID] = true
	}
	next := 1
	for i, c := range msg.Calls {
		if !aliasIDs[c.ID] || c.ProviderExecuted || c.HostedName != "" {
			continue
		}
		var id string
		for {
			id = fmt.Sprintf("fx_call_%d", next)
			next++
			if !taken[id] {
				break
			}
		}
		taken[id] = true
		msg.Calls[i].ID = id
		if msg.Chat != nil && len(msg.Chat.CallIDs) == len(msg.Calls) {
			msg.Chat.CallIDs[i] = id
		}
	}
}
