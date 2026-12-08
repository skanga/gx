package session

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"strings"
	"unicode/utf8"

	"gx/internal/jsonwire"
	"gx/internal/model"
)

type fxReplay struct {
	Source struct{ Provider, Model string }
	Parts  string `json:"parts_json"`
}

func (r fxReplay) restore(reply *model.Message, calls []InspectCall, revision int) error {
	if r.Source.Provider == "google" {
		replay, err := r.gemini(revision)
		if err == nil {
			reply.Gemini = replay
		}
		return err
	}
	if r.Source.Provider == "codex" {
		if !model.ValidModelID(r.Source.Model) || r.Parts == "" {
			return ErrInvalidSessionFormat
		}
		replay := &model.CodexReplay{Model: r.Source.Model, Parts: r.Parts, Checkpoints: revision, EndpointHash: fmt.Sprintf("%x", sha256.Sum256([]byte(model.CodexBaseURL)))}
		if _, err := model.ResponsesAssistantInput(reply.Content, replay); err != nil {
			return fmt.Errorf("%w: %v", ErrInvalidSessionFormat, err)
		}
		reply.Codex = replay
		return nil
	}
	replay, err := r.gateway(reply.Content, calls, revision)
	if err == nil {
		reply.Gateway = replay
	}
	return err
}

// A signed thought may omit its summary or contain several text blocks.
func (r fxReplay) gemini(revision int) (*model.GeminiReplay, error) {
	var steps []map[string]any
	raw := []byte(r.Parts)
	if !model.ValidModelID(r.Source.Model) || len(raw) > 4<<20 || !jsonwire.Valid(raw) || !jsonwire.ValidWithinDepth(r.Parts, 64) || json.Unmarshal(raw, &steps) != nil || len(steps) == 0 {
		return nil, ErrInvalidSessionFormat
	}
	replay := &model.GeminiReplay{Model: r.Source.Model, Checkpoints: revision}
	for _, step := range steps {
		sig, ok := step["signature"].(string)
		if step["type"] != "thought" || !ok {
			return nil, ErrInvalidSessionFormat
		}
		summary, present := step["summary"]
		thought := model.GeminiThought{Signature: sig, OmitSummary: !present}
		if present {
			parts, ok := summary.([]any)
			if !ok || len(step) != 3 {
				return nil, ErrInvalidSessionFormat
			}
			for _, part := range parts {
				block, ok := part.(map[string]any)
				text, isText := block["text"].(string)
				if !ok || len(block) != 2 || block["type"] != "text" || !isText {
					return nil, ErrInvalidSessionFormat
				}
				thought.SummaryParts = append(thought.SummaryParts, text)
			}
		} else if len(step) != 2 {
			return nil, ErrInvalidSessionFormat
		}
		replay.Thoughts = append(replay.Thoughts, thought)
	}
	return replay, nil
}

// fx stores text as byte ranges and calls by ID. gx stores the wire text and
// indexes into the message's calls so later tool ID remapping still works.
func (r fxReplay) gateway(content string, calls []InspectCall, revision int) (*model.GatewayReplay, error) {
	if r.Source.Provider != "gateway" {
		return nil, fmt.Errorf("gx cannot import %q assistant replay yet", r.Source.Provider)
	}
	var parts []struct {
		Type, Kind     string
		Text           *string
		Offset, Length *int
		CallID         string          `json:"toolCallId"`
		Options        json.RawMessage `json:"providerOptions"`
	}
	if !model.ValidModelID(r.Source.Model) || len(r.Parts) > 4<<20 || json.Unmarshal([]byte(r.Parts), &parts) != nil || parts == nil {
		return nil, ErrInvalidSessionFormat
	}
	replay := &model.GatewayReplay{Model: r.Source.Model, Checkpoints: revision}
	end := 0
	used := make(map[int]bool)
	for _, part := range parts {
		wire := map[string]any{"type": part.Type}
		if part.Options != nil {
			var options map[string]map[string]json.RawMessage
			if json.Unmarshal(part.Options, &options) != nil || options == nil {
				return nil, ErrInvalidSessionFormat
			}
			for _, o := range options {
				if o == nil {
					return nil, ErrInvalidSessionFormat
				}
			}
			wire["providerOptions"] = part.Options
		}
		switch part.Type {
		case "custom":
			if part.Kind == "" || part.Options == nil {
				return nil, ErrInvalidSessionFormat
			}
			wire["kind"] = part.Kind
		case "reasoning":
			if part.Text == nil {
				return nil, ErrInvalidSessionFormat
			}
			wire["text"] = *part.Text
		case "text":
			if part.Offset == nil || part.Length == nil {
				return nil, ErrInvalidSessionFormat
			}
			off, size := *part.Offset, *part.Length
			if off < end || off > len(content) || size < 0 || size > len(content)-off || off != end && (end == 0 || content[end:off] != "\n\n") {
				return nil, ErrInvalidSessionFormat
			}
			end = off + size
			if !utf8.ValidString(content[off:end]) {
				return nil, ErrInvalidSessionFormat
			}
			wire["text"] = content[off:end]
		case "tool-call":
			index := -1
			for i, c := range calls {
				if c.ID == part.CallID {
					index = i
					break
				}
			}
			if index < 0 || used[index] {
				return nil, ErrInvalidSessionFormat
			}
			used[index] = true
			wire["type"], wire["index"] = "gx-local-call", index
		default:
			return nil, ErrInvalidSessionFormat
		}
		raw, err := json.Marshal(wire)
		if err != nil {
			return nil, err
		}
		replay.Parts = append(replay.Parts, raw)
	}
	if end < len(content) {
		raw, _ := json.Marshal(map[string]string{"type": "text", "text": content[end:]})
		replay.Parts = append(replay.Parts, raw)
	}
	return replay, nil
}

// Also read the original summary in gx snapshots imported before provider
// checkpoints were supported. Notes retain its complete fx representation.
func (c *Checkpoint) restoreFXReplay() error {
	raw, ok := strings.CutPrefix(c.Notes, "fx-compactor-v1\n")
	if c.FX == nil || !ok {
		return nil
	}
	var payload struct {
		Runtime  []string `json:"runtime_context"`
		Provider *struct {
			Provider, Model, Text string
			Parts                 string   `json:"parts_json"`
			KeptTurns             uint64   `json:"kept_turns"`
			Anchor                string   `json:"reasoning_anchor"`
			Runtime               []string `json:"runtime_context"`
		}
	}
	if json.Unmarshal([]byte(raw), &payload) != nil {
		return nil
	}
	runtime := payload.Runtime
	if b := payload.Provider; b != nil {
		runtime = b.Runtime
		if b.Provider == "gateway" {
			var src fxReplay
			src.Source.Provider, src.Source.Model, src.Parts = b.Provider, b.Model, b.Parts
			replay, err := src.gateway(b.Text, nil, 0)
			if err != nil {
				return err
			}
			replay.ReasoningAnchor = b.Anchor
			c.Gateway = replay
			c.FX.blockText = b.Text
			c.FX.keptTurns = b.KeptTurns
		}
	}
	c.RuntimeBase = strings.Join(runtime, "\n\n")
	return nil
}

func (c *Checkpoint) UnmarshalJSON(raw []byte) error {
	type fields Checkpoint
	if err := json.Unmarshal(raw, (*fields)(c)); err != nil {
		return err
	}
	return c.restoreFXReplay()
}
