package model

import (
	"encoding/json"
	"errors"

	"gx/internal/jsonwire"
)

// ChatReplayFields separates signed provider metadata from its ordered tool associations.
func ChatReplayFields(parts string) (map[string]json.RawMessage, []string, error) {
	invalid := errors.New("invalid saved chat reasoning")
	if len(parts) > 4<<20 || !jsonwire.ValidWithinDepth(parts, 64) {
		return nil, nil, invalid
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal([]byte(parts), &fields) != nil {
		return nil, nil, invalid
	}
	var ids []string
	if json.Unmarshal(fields["_tool_call_ids"], &ids) != nil || ids == nil || len(ids) > 256 {
		return nil, nil, invalid
	}
	seen := make(map[string]bool, len(ids))
	for _, id := range ids {
		if len(id) == 0 || len(id) > 256 || seen[id] {
			return nil, nil, invalid
		}
		seen[id] = true
	}
	delete(fields, "_tool_call_ids")
	if len(fields) == 0 {
		return nil, nil, invalid
	}
	for key, v := range fields {
		switch key {
		case "reasoning", "reasoning_content":
			if string(v) != "null" && v[0] != '"' {
				return nil, nil, invalid
			}
		case "reasoning_details":
			var details []json.RawMessage
			if json.Unmarshal(v, &details) != nil {
				return nil, nil, invalid
			}
			for _, detail := range details {
				if detail[0] != '{' {
					return nil, nil, invalid
				}
			}
		default:
			return nil, nil, invalid
		}
	}
	return fields, ids, nil
}
