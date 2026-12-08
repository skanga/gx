package provider

import (
	"bytes"
	"encoding/json"
	"errors"
	"strings"

	"gx/internal/jsonwire"
	"gx/internal/model"
)

const maxChatReplay = 4 << 20

// Match the provider's compact JSON size without expanding HTML characters.
func compactReplayJSON(value any) ([]byte, error) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(value); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(b.Bytes(), []byte{'\n'}), nil
}

type chatReasoning struct {
	text        [2]strings.Builder
	seen, value [3]bool
	details     []json.RawMessage
	size        int
}

func (r *chatReasoning) count(n int) error {
	if n > maxChatReplay-r.size {
		return errors.New("chat reasoning exceeds replay limit")
	}
	r.size += n
	return nil
}

func (r *chatReasoning) accept(fields [3]json.RawMessage) error {
	for i, raw := range fields {
		if len(raw) == 0 {
			continue
		}
		r.seen[i] = true
		if string(raw) == "null" {
			continue
		}
		r.value[i] = true
		if i < 2 {
			var part string
			if err := json.Unmarshal(raw, &part); err != nil {
				return errInvalid
			}
			encoded, _ := compactReplayJSON(part)
			if err := r.count(len(encoded)); err != nil {
				return err
			}
			r.text[i].WriteString(part)
			continue
		}
		var items []json.RawMessage
		if json.Unmarshal(raw, &items) != nil {
			return errInvalid
		}
		for _, item := range items {
			if len(item) == 0 || item[0] != '{' || !jsonwire.ValidWithinDepth(string(item), 64) {
				return errInvalid
			}
			var compact bytes.Buffer
			if err := json.Compact(&compact, item); err != nil {
				return errInvalid
			}
			if err := r.count(compact.Len() + 1); err != nil {
				return err
			}
			r.details = append(r.details, compact.Bytes())
		}
	}
	return nil
}

func (r *chatReasoning) replay(calls []model.Call) (*model.ChatReplay, error) {
	if r.seen == [3]bool{} {
		return nil, nil
	}
	ids := make([]string, len(calls))
	for i, c := range calls {
		ids[i] = c.ID
	}
	fields := object{"_tool_call_ids": ids}
	for i, k := range []string{"reasoning", "reasoning_content", "reasoning_details"} {
		if !r.seen[i] {
			continue
		}
		fields[k] = nil
		if r.value[i] {
			if i < 2 {
				fields[k] = r.text[i].String()
			} else if r.details == nil {
				fields[k] = []json.RawMessage{}
			} else {
				fields[k] = r.details
			}
		}
	}
	encoded, err := compactReplayJSON(fields)
	if err != nil {
		return nil, err
	}
	if len(encoded) > maxChatReplay {
		return nil, errors.New("chat reasoning exceeds replay limit")
	}
	return &model.ChatReplay{Parts: string(encoded), CallIDs: ids}, nil
}

// A projected history may omit calls. Signed metadata travels only with the whole original batch.
func chatReplayMatches(m model.Message, binding, name string) bool {
	r := m.Chat
	if r == nil || r.Binding != binding || r.Model != name || len(r.CallIDs) != len(m.Calls) {
		return false
	}
	for i, c := range m.Calls {
		if c.ID != r.CallIDs[i] {
			return false
		}
	}
	return true
}
func replayChat(item object, m model.Message, binding, name string) ([]string, bool, error) {
	if !chatReplayMatches(m, binding, name) {
		return nil, false, nil
	}
	r := m.Chat
	invalid := errors.New("invalid saved chat reasoning")
	if len(r.Parts) > maxChatReplay || !jsonwire.ValidWithinDepth(r.Parts, 64) {
		return nil, false, invalid
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal([]byte(r.Parts), &fields) != nil {
		return nil, false, invalid
	}
	var ids []string
	if json.Unmarshal(fields["_tool_call_ids"], &ids) != nil || ids == nil || len(ids) != len(m.Calls) {
		return nil, false, invalid
	}
	seen := make(map[string]bool, len(ids))
	for _, id := range ids {
		if len(id) == 0 || len(id) > maxToolIDBytes || seen[id] {
			return nil, false, invalid
		}
		seen[id] = true
	}
	delete(fields, "_tool_call_ids")
	if len(fields) == 0 {
		return nil, false, invalid
	}
	for key, v := range fields {
		switch key {
		case "reasoning", "reasoning_content":
			if string(v) != "null" && v[0] != '"' {
				return nil, false, invalid
			}
		case "reasoning_details":
			var details []json.RawMessage
			if json.Unmarshal(v, &details) != nil {
				return nil, false, invalid
			}
			for _, detail := range details {
				if detail[0] != '{' {
					return nil, false, invalid
				}
			}
		default:
			return nil, false, invalid
		}
		item[key] = v
	}
	return ids, true, nil
}
