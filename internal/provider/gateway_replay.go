package provider

import (
	"bytes"
	"encoding/json"
	"errors"
	"strings"

	"gx/internal/model"
)

var errGatewayState = errors.New("InvalidProviderState")

type gatewaySegment struct {
	kind                        string
	reasoning                   strings.Builder
	offset, length, optionsSize int
	options                     object
	ended                       bool
}
type segmentKey struct{ kind, id string }

// Preserve first appearance order even when reasoning and text finish in a
// different order, or the provider reuses a finished ID after a search.
type gatewayReplay struct {
	parts                       []any
	latest                      map[segmentKey]*gatewaySegment
	needed                      bool
	cost                        int
	marked, hasText, lastMarked bool
}

func mergeGatewayOptions(dst, src object) {
	for key, value := range src {
		old, oldMap := dst[key].(map[string]any)
		next, newMap := value.(map[string]any)
		if oldMap && newMap {
			mergeGatewayOptions(old, next)
		} else {
			dst[key] = value
		}
	}
}

func gatewayOptions(raw json.RawMessage) (object, bool, bool, error) {
	if len(raw) == 0 {
		return nil, false, false, nil
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var opts object
	if err := dec.Decode(&opts); err != nil || opts == nil {
		return nil, false, false, errGatewayState
	}
	marked, needed := false, false
	for provider, fields := range opts {
		values, ok := fields.(map[string]any)
		if !ok {
			return nil, false, false, errGatewayState
		}
		if provider == "gateway" {
			continue
		}
		needed = true
		item, _ := values["itemId"].(string)
		phase, _ := values["phase"].(string)
		marked = marked || item != "" || phase != ""
	}
	return opts, marked, needed, nil
}

func (r *gatewayReplay) segment(event, id, delta string, offset int, raw json.RawMessage) (bool, error) {
	kind, stage, _ := strings.Cut(event, "-")
	opts, marked, metadata, err := gatewayOptions(raw)
	if err != nil || metadata && id == "" {
		return false, errGatewayState
	}
	if len(id) > maxToolIDBytes {
		return false, errors.New("ProviderStateTooLarge")
	}
	if r.latest == nil {
		r.latest = make(map[segmentKey]*gatewaySegment)
	}
	key := segmentKey{kind, id}
	part := r.latest[key]
	if part == nil || stage == "start" && part.ended {
		part = &gatewaySegment{kind: kind, offset: offset}
		r.latest[key] = part
		r.parts = append(r.parts, part)
		r.cost += len(id) + 64
	}
	if part.ended && stage == "delta" {
		return false, errGatewayState
	}
	if opts != nil {
		if part.options == nil {
			part.options = opts
		} else {
			mergeGatewayOptions(part.options, opts)
		}
		encoded, _ := json.Marshal(part.options)
		r.cost += len(encoded) - part.optionsSize
		part.optionsSize = len(encoded)
	}
	r.needed = r.needed || metadata || kind == "reasoning"
	separate := false
	switch stage {
	case "start":
		if kind == "text" {
			r.marked, r.hasText = marked, false
		}
	case "delta":
		if kind == "reasoning" {
			part.reasoning.WriteString(delta)
			r.cost += len(delta)
		}
		if kind == "text" && delta != "" && !r.hasText {
			separate = r.marked && r.lastMarked
			r.hasText, r.lastMarked = true, r.marked
		}
		if kind == "text" {
			if part.offset+part.length != offset {
				return false, errGatewayState
			}
			if separate {
				part.offset += 2
			}
			part.length += len(delta)
		}
	case "end":
		part.ended = true
	}
	if r.cost > 4<<20 {
		return false, errors.New("ProviderStateTooLarge")
	}
	return separate, nil
}

func (r *gatewayReplay) tool(part object) {
	// Untagged text resumes as a new block after a tool.
	delete(r.latest, segmentKey{"text", ""})
	r.parts = append(r.parts, part)
	r.needed = true
}

func (r *gatewayReplay) finish(content string) ([]json.RawMessage, error) {
	if !r.needed {
		return nil, nil
	}
	parts := make([]json.RawMessage, 0, len(r.parts))
	for _, entry := range r.parts {
		if s, ok := entry.(*gatewaySegment); ok {
			if !s.ended && s.kind == "reasoning" && s.options != nil {
				return nil, errGatewayState
			}
			text := s.reasoning.String()
			if s.kind == "text" {
				text = content[s.offset : s.offset+s.length]
			}
			p := object{"type": s.kind, "text": text}
			if s.options != nil {
				p["providerOptions"] = s.options
			}
			entry = p
		}
		raw, err := json.Marshal(entry)
		if err != nil {
			return nil, err
		}
		parts = append(parts, raw)
	}
	return parts, nil
}

// Local calls keep their ordinal in the saved replay. The session can assign
// a new ID before execution, and the next request must use the saved call.
func (r *gatewayReplay) localCall(index int, opts object, signed bool) {
	delete(r.latest, segmentKey{"text", ""})
	part := object{"type": "gx-local-call", "index": index}
	if opts != nil {
		part["providerOptions"] = opts
	}
	r.parts = append(r.parts, part)
	r.needed = r.needed || signed
}

func gatewayMessageParts(name string, m model.Message) []any {
	var parts []any
	emitted := make([]bool, len(m.Calls))
	local := func(index int, options json.RawMessage) {
		c := m.Calls[index]
		p := object{"type": "tool-call", "toolCallId": c.ID, "toolName": c.Name, "input": json.RawMessage(c.Arguments)}
		if len(options) > 0 {
			p["providerOptions"] = options
		}
		parts = append(parts, p)
		emitted[index] = true
	}
	if m.Role == "assistant" && m.Gateway != nil && (m.Gateway.Model == "" || m.Gateway.Model == name) {
		for _, raw := range m.Gateway.Parts {
			var ref struct {
				Type            string
				Index           int
				ProviderOptions json.RawMessage
			}
			if json.Unmarshal(raw, &ref) == nil && ref.Type == "gx-local-call" {
				if ref.Index >= 0 && ref.Index < len(emitted) && !emitted[ref.Index] {
					local(ref.Index, ref.ProviderOptions)
				}
			} else {
				parts = append(parts, raw)
			}
		}
	} else if m.Content != "" {
		parts = append(parts, object{"type": "text", "text": m.Content})
	}
	for i := range m.Calls {
		if !emitted[i] {
			local(i, nil)
		}
	}
	if parts == nil {
		return []any{}
	}
	return parts
}
