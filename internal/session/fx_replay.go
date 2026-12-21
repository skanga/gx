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
	Source struct {
		Provider legacyProvider
		Model    string
	}
	Parts string `json:"parts_json"`
}

var (
	codexReplayEndpoint = fmt.Sprintf("%x", sha256.Sum256([]byte(model.CodexBaseURL)))
	grokReplayEndpoint  = fmt.Sprintf("%x", sha256.Sum256([]byte(model.GrokBaseURL)))
)

func (r fxReplay) restore(reply *model.Message, calls []InspectCall, revision int) error {
	binding := string(r.Source.Provider)
	if strings.Contains(binding, ":fx-v1:") {
		return r.restoreConfigured(reply, calls, revision)
	}
	if r.Source.Provider == "google" {
		replay, err := r.gemini(revision)
		if err == nil {
			reply.Gemini = replay
		}
		return err
	}
	switch r.Source.Provider {
	case "codex":
		return r.restoreResponses(reply, revision, codexReplayEndpoint)
	case "grok":
		return r.restoreResponses(reply, revision, grokReplayEndpoint)
	}
	replay, err := r.gateway(reply.Content, calls, revision)
	if err == nil {
		reply.Gateway = replay
	}
	return err
}

// fx records the connection fingerprint without its protocol. The three
// configured protocols persist distinct replay shapes. Keep the original
// fingerprint until a request to that exact connection projects its history.
func (r fxReplay) restoreConfigured(reply *model.Message, calls []InspectCall, revision int) error {
	raw := []byte(r.Parts)
	if !model.ValidModelID(r.Source.Model) || len(raw) > 4<<20 || !jsonwire.Valid(raw) {
		return ErrInvalidSessionFormat
	}
	binding := string(r.Source.Provider)
	if strings.HasPrefix(strings.TrimSpace(r.Parts), "{") {
		_, ids, err := model.ChatReplayFields(r.Parts)
		if err != nil {
			return ErrInvalidSessionFormat
		}
		if len(ids) != len(calls) {
			return nil
		}
		for i, id := range ids {
			if calls[i].ID != id {
				return nil
			}
		}
		reply.Chat = &model.ChatReplay{Binding: binding, Model: r.Source.Model, Parts: r.Parts, CallIDs: ids, Checkpoints: revision}
		return nil
	}
	var blocks []map[string]json.RawMessage
	if !jsonwire.ValidWithinDepth(r.Parts, 64) || json.Unmarshal(raw, &blocks) != nil || len(blocks) == 0 {
		return ErrInvalidSessionFormat
	}
	var kind string
	if json.Unmarshal(blocks[0]["type"], &kind) != nil {
		return ErrInvalidSessionFormat
	}
	if kind == "thinking" || kind == "redacted_thinking" {
		replay := &model.AnthropicReplay{Connection: binding, Model: r.Source.Model, Checkpoints: revision}
		for _, block := range blocks {
			var b model.ThinkingBlock
			field := func(key string, dst *string) bool {
				v := block[key]
				return len(v) > 0 && v[0] == '"' && json.Unmarshal(v, dst) == nil
			}
			if !field("type", &kind) {
				return ErrInvalidSessionFormat
			}
			switch kind {
			case "thinking":
				if len(block) != 3 || !field("thinking", &b.Text) || !field("signature", &b.Signature) {
					return ErrInvalidSessionFormat
				}
			case "redacted_thinking":
				if len(block) != 2 || !field("data", &b.Text) {
					return ErrInvalidSessionFormat
				}
				b.Redacted = true
			default:
				return ErrInvalidSessionFormat
			}
			replay.Blocks = append(replay.Blocks, b)
		}
		reply.Anthropic = replay
		return nil
	}
	return r.restoreResponses(reply, revision, binding)
}

func (r fxReplay) restoreResponses(reply *model.Message, revision int, binding string) error {
	if !model.ValidModelID(r.Source.Model) || r.Parts == "" {
		return ErrInvalidSessionFormat
	}
	replay := &model.CodexReplay{EndpointHash: binding, Model: r.Source.Model, Parts: r.Parts, Checkpoints: revision}
	if _, err := model.ResponsesAssistantInput(reply.Content, replay); err != nil {
		return ErrInvalidSessionFormat
	}
	reply.Codex = replay
	return nil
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
		ToolboxMenu *model.ToolboxMenu `json:"toolbox_menu"`
		Runtime     []string           `json:"runtime_context"`
		Provider    *struct {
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
	c.ToolboxMenu = payload.ToolboxMenu
	runtime := payload.Runtime
	if b := payload.Provider; b != nil {
		runtime = b.Runtime
		if b.Provider == "gateway" {
			var src fxReplay
			src.Source.Provider, src.Source.Model, src.Parts = legacyProvider(b.Provider), b.Model, b.Parts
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
