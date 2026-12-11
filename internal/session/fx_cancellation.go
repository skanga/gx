package session

import (
	"bytes"
	"encoding/json"
	"strings"

	"gx/internal/jsonwire"
)

type fxCallNote struct {
	CallID, Subagents, Kind, Target, Display string
}

// These fx transcript notes identify a tool call. Only cancelled waits carry
// subagent names. Unknown fields are reserved for newer writers.
func readFXCallNote(kind string, data json.RawMessage) (fxCallNote, bool) {
	var note fxCallNote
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
		case "kind", "target":
			if kind != "opened_record" {
				continue
			}
			if field == "kind" {
				if note.Kind != "" || json.Unmarshal(raw, &note.Kind) != nil || !validOpenedKind(note.Kind) {
					return note, false
				}
			} else if note.Target != "" || json.Unmarshal(raw, &note.Target) != nil || len(note.Target) == 0 || len(note.Target) > 1024 {
				return note, false
			}
		case "display_output":
			if kind != "tool_display_output" {
				continue
			}
			if note.Display != "" || json.Unmarshal(raw, &note.Display) != nil || len(note.Display) == 0 || len(note.Display) > 64<<20 {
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
	return note, note.CallID != "" && (kind != "opened_record" || note.Kind != "" && note.Target != "") && (kind != "tool_display_output" || note.Display != "")
}

// The item may follow another result in a parallel batch. Only results already
// observed within the open turn are eligible. The first valid presentation wins.
func (note fxCallNote) attachResult(kind string, operations []Operation) {
	for i := len(operations) - 1; i >= 0; i-- {
		op := &operations[i]
		if op.Call.ID != note.CallID || op.Legacy == nil {
			continue
		}
		switch kind {
		case "subagent_started":
			if op.Call.Name == "subagent" {
				op.SubagentStarted = true
			}
		case "opened_record":
			if op.Call.Name == "read_tool_result" && op.OpenedRecord == nil {
				op.OpenedRecord = &OpenedRecord{Kind: note.Kind, Target: note.Target}
			}
		case "tool_display_output":
			if op.Status == "error" && op.DisplayError == "" && note.Display != op.Legacy.Output && note.Display != op.Result {
				op.DisplayError = note.Display
			}
		}
		return
	}
}
