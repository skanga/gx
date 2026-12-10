package session

import (
	"encoding/json"
	"slices"
	"strings"

	"gx/internal/jsonwire"
)

// A checkpoint can include inline snapshots, full review rows, or a handle
// into the originating session's diff store. Only one source may be present.
func validCheckpointFileReview(raw json.RawMessage) bool {
	var fields map[string]json.RawMessage
	if !jsonwire.Valid(raw) || !jsonwire.ValidWithinDepth(string(raw), 256) || json.Unmarshal(raw, &fields) != nil {
		return false
	}
	keys := "path kind lines additions deletions truncated previous_content after_content lifecycle_id"
	for _, optional := range []string{"content_handle", "review_lines"} {
		if fields[optional] != nil {
			keys += " " + optional
		}
	}
	var p struct {
		Path                 *jsonwire.DurableText
		Kind                 string
		Lines                []json.RawMessage
		Additions, Deletions *uint64
		Truncated            *bool
		Previous             *jsonwire.DurableText `json:"previous_content"`
		After                *jsonwire.DurableText `json:"after_content"`
		Handle               *jsonwire.DurableText `json:"content_handle"`
		Review               []json.RawMessage     `json:"review_lines"`
	}
	if !recoveryFields(fields, keys) || json.Unmarshal(raw, &p) != nil || p.Path == nil || p.Lines == nil || p.Additions == nil || p.Deletions == nil || p.Truncated == nil || p.Kind != "added" && p.Kind != "edited" {
		return false
	}
	if p.Handle != nil && (!strings.HasPrefix(string(*p.Handle), "diff-") || !strings.HasSuffix(string(*p.Handle), ".json") || p.Review != nil) {
		return false
	}
	if (p.Handle != nil || p.Review != nil) && (p.Previous != nil || p.After != nil) {
		return false
	}
	if lifecycle := fields["lifecycle_id"]; string(lifecycle) != "null" {
		var id struct {
			Turn *uint64               `json:"turn_id"`
			Call *jsonwire.DurableText `json:"call_id"`
		}
		if v3Decode(lifecycle, &id) != nil || id.Turn == nil || id.Call == nil {
			return false
		}
	}
	for _, rows := range [][]json.RawMessage{p.Lines, p.Review} {
		for _, row := range rows {
			var keys map[string]json.RawMessage
			var line struct {
				Kind string
				Old  *uint32 `json:"old_line"`
				New  *uint32 `json:"new_line"`
				Text *jsonwire.DurableText
			}
			if json.Unmarshal(row, &keys) != nil || !recoveryFields(keys, "kind old_line new_line text") || json.Unmarshal(row, &line) != nil || line.Text == nil || !slices.Contains([]string{"addition", "deletion", "context", "elision", "notice"}, line.Kind) {
				return false
			}
		}
	}
	return true
}
