package model

import (
	"encoding/json"
	"errors"
	"strings"
	"unicode/utf8"

	"gx/internal/jsonwire"
)

// Default subscription endpoints identify the origin of saved Responses replay.
const (
	CodexBaseURL = "https://chatgpt.com/backend-api/codex"
	GrokBaseURL  = "https://cli-chat-proxy.grok.com/v1"
)

// Responses replay contains reasoning items interleaved with byte ranges in
// the assistant's visible text. Older saves tag the entire reply with a phase.
func ResponsesAssistantInput(content string, replay *CodexReplay) ([]map[string]any, error) {
	var input []map[string]any
	text := func(s, phase string) {
		item := map[string]any{"type": "message", "role": "assistant", "status": "completed", "content": []map[string]any{{"type": "output_text", "text": s, "annotations": []string{}}}}
		if phase != "" {
			item["phase"] = phase
		}
		input = append(input, item)
	}
	if replay == nil || replay.Parts == "" {
		if replay != nil {
			for _, r := range replay.Items {
				item := map[string]any{"type": "reasoning", "encrypted_content": r.Encrypted, "summary": r.Summary}
				if r.ID != "" {
					item["id"] = r.ID
				}
				input = append(input, item)
			}
		}
		if content != "" {
			text(content, "")
		}
		return input, nil
	}
	bad := errors.New("invalid Responses replay")
	var parts []map[string]json.RawMessage
	if len(replay.Parts) > 4<<20 || !jsonwire.Valid([]byte(replay.Parts)) || !jsonwire.ValidWithinDepth(replay.Parts, 10000) || json.Unmarshal([]byte(replay.Parts), &parts) != nil || parts == nil {
		return nil, bad
	}
	end := -1
	legacyPhase := ""
	for _, p := range parts {
		var kind string
		if json.Unmarshal(p["type"], &kind) != nil {
			return nil, bad
		}
		switch kind {
		case "reasoning":
			item := make(map[string]any, len(p))
			for key, value := range p {
				item[key] = value
			}
			input = append(input, item)
		case "message":
			var phase string
			if raw := p["phase"]; raw != nil && json.Unmarshal(raw, &phase) != nil {
				return nil, bad
			}
			if phase != "commentary" && phase != "final_answer" {
				phase = ""
			}
			if p["offset"] == nil && p["length"] == nil {
				if phase == "" || end >= 0 || legacyPhase != "" && legacyPhase != phase {
					return nil, bad
				}
				legacyPhase = phase
				continue
			}
			var off, size *int
			if json.Unmarshal(p["offset"], &off) != nil || off == nil || json.Unmarshal(p["length"], &size) != nil || size == nil {
				return nil, bad
			}
			if legacyPhase != "" || *off < 0 || *off > len(content) || *size <= 0 || *size > len(content)-*off {
				return nil, bad
			}
			if end < 0 && *off != 0 || end >= 0 && (*off < end || content[end:*off] != "\n\n") {
				return nil, bad
			}
			end = *off + *size
			span := content[*off:end]
			if !utf8.ValidString(span) {
				return nil, bad
			}
			text(span, phase)
		default:
			return nil, bad
		}
	}
	if end >= 0 {
		if !strings.HasPrefix("\n\n", content[end:]) {
			return nil, bad
		}
	} else if content != "" {
		text(content, legacyPhase)
	}
	return input, nil
}

// ReasoningSummaryTokens estimates visible reasoning when the server omitted usage.
func (r *CodexReplay) ReasoningSummaryTokens() uint64 {
	items := r.Items
	if r.Parts != "" {
		var parts []struct {
			Type    string
			Summary []ReasoningSummary
		}
		if json.Unmarshal([]byte(r.Parts), &parts) != nil {
			return 0
		}
		var total uint64
		for _, p := range parts {
			if p.Type == "reasoning" {
				total += summaryTokens(p.Summary)
			}
		}
		return total
	}
	var total uint64
	for _, item := range items {
		total += summaryTokens(item.Summary)
	}
	return total
}
func summaryTokens(parts []ReasoningSummary) uint64 {
	var total uint64
	for _, p := range parts {
		total += TextTokens(p.Text)
	}
	return total
}
