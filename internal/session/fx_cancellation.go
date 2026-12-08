package session

import (
	"bytes"
	"encoding/json"
	"strings"

	"gx/internal/jsonwire"
)

type fxCancellationNote struct {
	CallID, Subagents string
}

// fx keeps the last readable note of each kind in the turn. A malformed
// replacement leaves the previous note intact.
func readFXCancellationNote(kind string, data json.RawMessage) (fxCancellationNote, bool) {
	var note fxCancellationNote
	if !jsonwire.Valid(data) {
		return note, false
	}
	d := json.NewDecoder(bytes.NewReader(data))
	if start, _ := d.Token(); start != json.Delim('{') {
		return note, false
	}
	var sawNames bool
	for d.More() {
		field, _ := d.Token()
		var raw json.RawMessage
		if d.Decode(&raw) != nil {
			return note, false
		}
		switch field {
		case "call_id":
			if note.CallID != "" || json.Unmarshal(raw, &note.CallID) != nil || len(note.CallID) == 0 || len(note.CallID) > 256 {
				return note, false
			}
		case "subagents":
			if kind != "cancelled_wait" {
				continue
			}
			if sawNames {
				return note, false
			}
			sawNames = true
			if string(raw) == "null" {
				continue
			}
			if json.Unmarshal(raw, &note.Subagents) != nil || len(note.Subagents) == 0 || len(note.Subagents) > 1024 || strings.ContainsFunc(note.Subagents, func(r rune) bool { return r < 32 || r == 127 }) {
				return note, false
			}
		}
	}
	return note, note.CallID != ""
}
