package session

import (
	"encoding/json"
	"slices"
)

var fileEvidenceActions = []string{"read", "write", "edit", "delete", "rename", "copy", "search", "list", "unknown"}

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
		if !slices.Contains(fileEvidenceActions, file.Action) || file.Status != "success" && file.Status != "failure" {
			return nil, ErrInvalidSessionFormat
		}
		files = append(files, file)
	}
	return files, nil
}

// Conversation frames predate the checkpoint format and supply defaults for
// omitted flags, action, and status. A rename retains both recorded paths.
func legacyFrameFile(raw json.RawMessage) (FileEvidence, bool) {
	file := FileEvidence{Action: "unknown", Status: "success"}
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil {
		return file, false
	}
	for key, value := range fields {
		var dest any
		switch key {
		case "path":
			dest = &file.Path
		case "new_path":
			dest = &file.NewPath
		case "tool_name":
			dest = &file.Tool
		case "tool_call_id":
			dest = &file.CallID
		case "action", "status":
			var ok bool
			if key == "action" {
				file.Action, ok = legacyEnumName(value, fileEvidenceActions...)
			} else {
				file.Status, ok = legacyEnumName(value, "success", "failure")
			}
			if !ok {
				return file, false
			}
			continue
		case "stale":
			dest = &file.Stale
		case "model_view_covers_full_file":
			dest = &file.FullFileView
		default:
			return file, false
		}
		if (key != "new_path" && string(value) == "null") || json.Unmarshal(value, dest) != nil {
			return file, false
		}
	}
	validPath := func(path string) bool { return len(path) > 0 && len(path) <= legacyImagePathLimit() }
	return file, validPath(file.Path) && (file.NewPath == nil || validPath(*file.NewPath)) &&
		validConversationIdentity(file.CallID) && validConversationIdentity(file.Tool)
}
