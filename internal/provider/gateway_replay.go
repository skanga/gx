package provider

import (
	"bytes"
	"cmp"
	"context"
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

type gatewayToolPart struct {
	startOrder  int // One-based order of distinct tool-input-start events.
	wire        object
	options     object
	optionsSize int
	signed      bool
}

// Preserve first appearance order even when reasoning and text finish in a
// different order, or the provider reuses a finished ID after a search.
type gatewayReplay struct {
	parts                       []any
	latest                      map[segmentKey]*gatewaySegment
	tools                       map[string]*gatewayToolPart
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

// A signature can arrive before the arguments. Reserve the position on
// first sight, then bind it to the authoritative call when that arrives.
func (r *gatewayReplay) observeTool(id string, raw json.RawMessage) (*gatewayToolPart, error) {
	if r.tools == nil {
		r.tools = make(map[string]*gatewayToolPart)
	}
	p := r.tools[id]
	if p == nil {
		p = &gatewayToolPart{}
		r.tools[id] = p
		r.parts = append(r.parts, p)
		r.cost += len(id) + 64
	}
	opts, _, signed, err := gatewayOptions(raw)
	if err != nil {
		return nil, err
	}
	if opts != nil {
		if p.options == nil {
			p.options = opts
		} else {
			mergeGatewayOptions(p.options, opts)
		}
		encoded, _ := json.Marshal(p.options)
		r.cost += len(encoded) - p.optionsSize
		p.optionsSize = len(encoded)
	}
	p.signed = p.signed || signed
	r.needed = r.needed || signed
	if r.cost > 4<<20 {
		return nil, errors.New("ProviderStateTooLarge")
	}
	return p, nil
}

func (r *gatewayReplay) finish(content string) ([]json.RawMessage, error) {
	if !r.needed {
		return nil, nil
	}
	parts := make([]json.RawMessage, 0, len(r.parts))
	for _, entry := range r.parts {
		if p, ok := entry.(*gatewayToolPart); ok {
			if p.wire == nil {
				if p.signed {
					return nil, errGatewayState
				}
				continue
			}
			if p.options != nil {
				p.wire["providerOptions"] = p.options
			}
			entry = p.wire
		}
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

func gatewayMessageParts(name string, m model.Message) []any {
	var parts []any
	emitted := make([]bool, len(m.Calls))
	local := func(index int, options json.RawMessage) {
		c := m.Calls[index]
		p := object{"type": "tool-call", "toolCallId": cmp.Or(c.GatewayRepeatOf, c.ID), "toolName": c.Name, "input": json.RawMessage(c.Arguments)}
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

type recoveredToolIDsKey struct{}

func WithRecoveredToolIDs(ctx context.Context, ids map[string]bool) context.Context {
	if len(ids) == 0 {
		return ctx
	}
	return context.WithValue(ctx, recoveredToolIDsKey{}, ids)
}

// Select the signed replay parts for admitted hosted calls. When removing
// duplicates, all other parts of the successful response stay in order.
func selectGatewayToolParts(parts []json.RawMessage, ids map[string]bool, keep bool) []json.RawMessage {
	var result []json.RawMessage
	for _, raw := range parts {
		var part struct{ Type, ToolCallID string }
		_ = json.Unmarshal(raw, &part)
		selected := (part.Type == "tool-call" || part.Type == "tool-result") && ids[part.ToolCallID]
		if keep && part.Type == "reasoning" || selected == keep {
			result = append(result, raw)
		}
	}
	return result
}

// completeBeforeCut keeps only valid calls followed by another observed
// start. Reindex their replay references before serializing signed parts.
func (r *gatewayReplay) completeBeforeCut(calls []model.Call, starts int, cut *model.OutputCut) []model.Call {
	kept := calls[:0]
	for _, call := range calls {
		part := r.tools[call.ID]
		if !cut.ProviderExecuted && part.startOrder > 0 && part.startOrder < starts && call.ArgumentError == "" {
			part.wire["index"] = len(kept)
			kept = append(kept, call)
			continue
		}
		part.wire = nil
		part.signed = false
		cut.Skipped++
		if cut.FirstTool == "" {
			cut.FirstTool = call.Name
		}
	}
	return kept
}
