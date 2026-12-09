package session

import (
	"cmp"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"strings"

	"gx/internal/model"
)

// fx encodes built-in providers as strings and configured providers as a name
// and digest. Only an exact binding can carry opaque provider data forward.
func checkpointReplaySource(binding string) (any, error) {
	switch binding {
	case "gateway", "google", "codex":
		return binding, nil
	}
	name, digest, ok := strings.Cut(binding, ":fx-v1:")
	if !ok {
		return nil, unsupportedHistory
	}
	source := map[string]string{"name": name, "binding": digest}
	raw, err := json.Marshal(source)
	var parsed legacyProvider
	if err != nil || json.Unmarshal(raw, &parsed) != nil || string(parsed) != binding {
		return nil, unsupportedHistory
	}
	return source, nil
}

func encodeCheckpointReplay(m *model.Message) (json.RawMessage, error) {
	var binding, name, parts string
	switch {
	case m.Codex != nil:
		r := m.Codex
		binding, name, parts = cmp.Or(r.FXBinding, r.EndpointHash), r.Model, r.Parts
		if binding == fmt.Sprintf("%x", sha256.Sum256([]byte(model.CodexBaseURL))) {
			binding = "codex"
		}
		if parts == "" && len(r.Items) > 0 {
			items := make([]map[string]any, 0, len(r.Items))
			for _, item := range r.Items {
				v := map[string]any{"type": "reasoning", "encrypted_content": item.Encrypted, "summary": item.Summary}
				if item.ID != "" {
					v["id"] = item.ID
				}
				items = append(items, v)
			}
			b, _ := json.Marshal(items)
			parts = string(b)
		}
	case m.Gemini != nil:
		r := m.Gemini
		binding, name = "google", r.Model
		thoughts := make([]map[string]any, 0, len(r.Thoughts))
		for _, t := range r.Thoughts {
			v := map[string]any{"type": "thought", "signature": t.Signature}
			if !t.OmitSummary {
				lines := t.SummaryParts
				if t.Summary != "" {
					lines = append([]string{t.Summary}, lines...)
				}
				blocks := make([]map[string]string, 0, len(lines))
				for _, line := range lines {
					blocks = append(blocks, map[string]string{"type": "text", "text": line})
				}
				v["summary"] = blocks
			}
			thoughts = append(thoughts, v)
		}
		b, _ := json.Marshal(thoughts)
		parts = string(b)
	case m.Gateway != nil:
		r := m.Gateway
		if r.ReasoningAnchor != "" || r.Continue || len(r.RecoveredIDs) > 0 {
			return nil, unsupportedHistory
		}
		binding, name = "gateway", r.Model
		b, err := checkpointGatewayParts(m)
		if err != nil {
			return nil, err
		}
		parts = string(b)
	case m.Chat != nil:
		binding, name, parts = cmp.Or(m.Chat.FXBinding, m.Chat.Binding), m.Chat.Model, m.Chat.Parts
	case m.Anthropic != nil:
		r := m.Anthropic
		binding, name = cmp.Or(r.FXBinding, r.Connection), r.Model
		blocks := make([]map[string]string, 0, len(r.Blocks))
		for _, b := range r.Blocks {
			if b.Redacted {
				blocks = append(blocks, map[string]string{"type": "redacted_thinking", "data": b.Text})
			} else {
				blocks = append(blocks, map[string]string{"type": "thinking", "thinking": b.Text, "signature": b.Signature})
			}
		}
		b, _ := json.Marshal(blocks)
		parts = string(b)
	default:
		return nil, nil
	}
	source, err := checkpointReplaySource(binding)
	if err != nil {
		return nil, err
	}
	if !model.ValidModelID(name) || parts == "" || len(parts) > maxEngineCheckpoint || !json.Valid([]byte(parts)) {
		return nil, invalidCheckpoint
	}
	return json.Marshal(map[string]any{"source": map[string]any{"provider": source, "model": name}, "parts_json": parts})
}

func checkpointGatewayParts(m *model.Message) ([]byte, error) {
	parts := make([]map[string]json.RawMessage, 0, len(m.Gateway.Parts))
	offset := 0
	for _, raw := range m.Gateway.Parts {
		var p map[string]json.RawMessage
		var kind string
		if json.Unmarshal(raw, &p) != nil || json.Unmarshal(p["type"], &kind) != nil {
			return nil, invalidCheckpoint
		}
		switch kind {
		case "text":
			var text string
			if json.Unmarshal(p["text"], &text) != nil {
				return nil, invalidCheckpoint
			}
			if !strings.HasPrefix(m.Content[offset:], text) && offset > 0 && strings.HasPrefix(m.Content[offset:], "\n\n"+text) {
				offset += 2
			}
			if !strings.HasPrefix(m.Content[offset:], text) {
				return nil, unsupportedHistory
			}
			delete(p, "text")
			p["offset"], _ = json.Marshal(offset)
			p["length"], _ = json.Marshal(len(text))
			offset += len(text)
		case "gx-local-call":
			var idx int
			if json.Unmarshal(p["index"], &idx) != nil || idx < 0 || idx >= len(m.Calls) {
				return nil, invalidCheckpoint
			}
			delete(p, "index")
			p["type"] = json.RawMessage(`"tool-call"`)
			p["toolCallId"], _ = json.Marshal(m.Calls[idx].ID)
		case "reasoning", "custom":
		default:
			return nil, unsupportedHistory
		}
		parts = append(parts, p)
	}
	return json.Marshal(parts)
}

func restoreCheckpointReplay(raw json.RawMessage, m *model.Message) error {
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	var r fxReplay
	if json.Unmarshal(raw, &r) != nil {
		return invalidCheckpoint
	}
	calls := make([]InspectCall, len(m.Calls))
	for i, c := range m.Calls {
		calls[i] = InspectCall{ID: c.ID, Name: c.Name, Arguments: c.Arguments}
	}
	if err := r.restore(m, calls, 0); err != nil {
		return err
	}
	if !hasProviderReplay(m) {
		return invalidCheckpoint
	}
	return nil
}
