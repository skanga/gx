package session

import (
	"encoding/json"
	"slices"
)

// Inline sessions may omit new_path. Checkpoint writers always include it,
// with null for operations that have no destination path.
func decodeFileEvidence(rows []json.RawMessage, checkpoint bool) ([]FileEvidence, error) {
	files := make([]FileEvidence, 0, len(rows))
	for _, raw := range rows {
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(raw, &fields); err != nil {
			return nil, ErrInvalidSessionFormat
		}
		for _, key := range []string{"path", "tool_call_id", "tool_name", "action", "status", "model_view_covers_full_file", "stale"} {
			if fields[key] == nil || string(fields[key]) == "null" {
				return nil, ErrInvalidSessionFormat
			}
		}
		if checkpoint && (len(fields) != 8 || fields["new_path"] == nil) {
			return nil, ErrInvalidSessionFormat
		}
		var file FileEvidence
		if err := json.Unmarshal(raw, &file); err != nil {
			return nil, ErrInvalidSessionFormat
		}
		if !slices.Contains([]string{"read", "write", "edit", "delete", "rename", "copy", "search", "list", "unknown"}, file.Action) || file.Status != "success" && file.Status != "failure" {
			return nil, ErrInvalidSessionFormat
		}
		files = append(files, file)
	}
	return files, nil
}
