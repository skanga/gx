package session

import (
	"bytes"
	"encoding/json"
	"fmt"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"gx/internal/jsonwire"
)

type legacyFrame struct {
	stamp int64
	kind  string
	data  json.RawMessage
}

// fx's catalog reads individual frames. Transcript inspection and replay
// additionally require their sequence numbers to be contiguous.
func decodeLegacyFrame(line []byte, number int, ordered bool) (legacyFrame, error) {
	fail := func(reason string) (legacyFrame, error) {
		return legacyFrame{}, legacyFormatError(fmt.Sprintf("events.jsonl line %d %s", number, reason))
	}
	if !json.Valid(line) {
		return fail("is not valid JSON")
	}
	var version uint64 = 3
	var seq uint64
	var frame legacyFrame
	var hasStamp bool
	seen := make(map[string]bool, 4)
	for key, value := range jsonwire.ObjectFields(line) {
		if seen[key] {
			return fail("is not a valid event")
		}
		seen[key] = true
		var err error
		switch key {
		case "schema_version":
			version, err = legacyInteger(value, true)
		case "seq":
			seq, err = legacyInteger(value, true)
		case "timestamp_ms":
			frame.stamp, err = legacyTimestamp(value)
			hasStamp = true
		case "event":
			for name, data := range jsonwire.ObjectFields(value) {
				if frame.data != nil {
					return fail("is not a valid event")
				}
				frame.kind, frame.data = name, data
			}
		default:
			return fail("is not a valid event")
		}
		if err != nil {
			return fail("is not a valid event")
		}
	}
	if version < 1 || version > 3 || !hasStamp || frame.stamp < 0 || seq == 0 {
		return fail("is not a valid event")
	}

	switch frame.kind {
	case "assistant":
		if !validLegacyAssistantFrame(frame.data, int(version)) {
			return fail("is not a valid event")
		}
	case "user", "steering":
		if !validLegacyPromptFrame(frame.kind, frame.data) {
			return fail("is not a valid event")
		}
	case "tool_call":
		var ok bool
		frame.data, ok = normalizeLegacyToolCall(frame.data)
		if !ok {
			return fail("is not a valid event")
		}
	case "interrupted", "turn_completed":
		var ok bool
		frame.data, ok = normalizeLegacyTurnEnd(frame.kind, frame.data)
		if !ok {
			return fail("is not a valid event")
		}
	case "tool_result":
		var ok bool
		frame.data, ok = normalizeLegacyToolResult(frame.data)
		if !ok {
			return fail("is not a valid event")
		}
	case "context_checkpoint":
	default:
		return fail("is not a valid event")
	}
	if ordered && seq != uint64(number) {
		return fail("is out of order")
	}
	return frame, nil
}

// v1 accepts both enum names and integer tags in conversation frames.
func legacyEnumName(raw json.RawMessage, names ...string) (string, bool) {
	tag := string(raw)
	if len(raw) > 0 && raw[0] == '"' {
		if json.Unmarshal(raw, &tag) != nil {
			return "", false
		}
		if slices.Contains(names, tag) {
			return tag, true
		}
	}
	tag = strings.TrimPrefix(tag, "+")
	if strings.HasPrefix(tag, "_") || strings.HasSuffix(tag, "_") {
		return "", false
	}
	n, err := strconv.ParseUint(strings.ReplaceAll(tag, "_", ""), 10, 8)
	if err != nil || int(n) >= len(names) {
		return "", false
	}
	return names[n], true
}

func normalizeLegacyTurnEnd(kind string, raw json.RawMessage) (json.RawMessage, bool) {
	var fields map[string]json.RawMessage
	if !jsonwire.Valid(raw) || !jsonwire.ValidWithinDepth(string(raw), 256) || json.Unmarshal(raw, &fields) != nil || fields == nil {
		return nil, false
	}
	if files := fields["files"]; files != nil {
		var rows []json.RawMessage
		if json.Unmarshal(files, &rows) != nil || rows == nil {
			return nil, false
		}
		evidence := make([]FileEvidence, len(rows))
		for i, row := range rows {
			file, ok := legacyFrameFile(row)
			if !ok {
				return nil, false
			}
			evidence[i] = file
		}
		fields["files"], _ = json.Marshal(evidence)
	}
	if kind == "turn_completed" {
		for key := range fields {
			if key != "files" && key != "turn_summary" {
				return nil, false
			}
		}
		data, err := json.Marshal(fields)
		return data, err == nil
	}
	return normalizeLegacyInterruption(fields)
}

func normalizeLegacyInterruption(fields map[string]json.RawMessage) (json.RawMessage, bool) {
	for key := range fields {
		switch key {
		case "reason", "cancellation_origin", "partial_text", "command_replay_ref", "command_replay_bytes", "command_artifact_ref", "files", "turn_summary":
		default:
			return nil, false
		}
	}
	reason, ok := legacyEnumName(fields["reason"], "cancelled", "failed")
	if !ok {
		return nil, false
	}
	fields["reason"], _ = json.Marshal(reason)
	size := fields["command_replay_bytes"]
	hasSize := size != nil && string(size) != "null"
	if hasSize {
		var n uint64
		if json.Unmarshal(size, &n) != nil {
			parsed, err := legacyTimestamp(size)
			if err != nil || parsed < 0 {
				return nil, false
			}
			n = uint64(parsed)
			fields["command_replay_bytes"] = json.RawMessage(strconv.FormatUint(n, 10))
		}
	}
	for _, key := range []string{"command_replay_ref", "command_artifact_ref"} {
		v := fields[key]
		present := v != nil && string(v) != "null"
		var handle string
		if key == "command_replay_ref" && present != hasSize || present && (json.Unmarshal(v, &handle) != nil || !validConversationIdentity(handle)) {
			return nil, false
		}
	}
	data, err := json.Marshal(fields)
	return data, err == nil && validFXInterruption(data)
}

func validLegacyAssistantFrame(data json.RawMessage, version int) bool {
	standalone := false
	reply := struct {
		Text       *string   `json:"text"`
		Standalone *bool     `json:"standalone_response"`
		Replay     *fxReplay `json:"provider_replay"`
	}{Standalone: &standalone}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&reply) != nil || reply.Text == nil || reply.Standalone == nil {
		return false
	}
	if version == 1 {
		return *reply.Text != "" && reply.Replay == nil
	}
	if reply.Replay == nil {
		return true
	}
	r := reply.Replay
	return r.Source.Provider != "" && len(r.Source.Model) > 0 && len(r.Source.Model) <= 1024 &&
		len(r.Parts) > 0 && len(r.Parts) <= 4<<20
}

// The v1 format stores only text in a steering message. A user message may
// also carry attachments and a work ID. Both omit their in-memory input ID.
func validLegacyPromptFrame(kind string, data json.RawMessage) bool {
	var fields map[string]json.RawMessage
	if json.Unmarshal(data, &fields) != nil {
		return false
	}
	var text string
	if json.Unmarshal(fields["text"], &text) != nil || text == "" {
		return false
	}
	delete(fields, "text")
	if kind == "steering" {
		return len(fields) == 0
	}
	if raw, ok := fields["work_id"]; ok {
		var work *string
		if json.Unmarshal(raw, &work) != nil || work != nil && !validConversationIdentity(*work) {
			return false
		}
		delete(fields, "work_id")
	}
	if raw, ok := fields["images"]; ok {
		var images []struct {
			TurnImage
			ID       uint    `json:"id"`
			Snapshot *string `json:"snapshot_path"`
			Digest   *string `json:"snapshot_sha256"`
			Inline   *string `json:"inline_data"`
			Source   *string `json:"source_ref"`
			Blob     *string `json:"blob_path"`
		}
		decoder := json.NewDecoder(bytes.NewReader(raw))
		decoder.DisallowUnknownFields()
		if decoder.Decode(&images) != nil || images == nil || len(images) > 128 {
			return false
		}
		for _, image := range images {
			if len(image.Path) == 0 || len(image.Path) > legacyImagePathLimit() || len(image.MediaType) == 0 || len(image.MediaType) > 256 {
				return false
			}
		}
		delete(fields, "images")
	}
	return len(fields) == 0
}

func validConversationIdentity(id string) bool {
	return len(id) > 0 && len(id) <= 256 && utf8.ValidString(id)
}

// fx bounds attachment paths by Zig's std.Io.Dir.max_path_bytes.
func legacyImagePathLimit() int {
	switch runtime.GOOS {
	case "windows":
		return 32767*3 + 1
	case "plan9":
		return 1023
	case "darwin", "ios", "freebsd", "openbsd", "netbsd", "dragonfly", "solaris", "illumos":
		return 1024
	default:
		return 4096
	}
}

func normalizeLegacyToolCall(raw json.RawMessage) (json.RawMessage, bool) {
	var fields map[string]json.RawMessage
	if !jsonwire.Valid(raw) || !jsonwire.ValidWithinDepth(string(raw), 256) || json.Unmarshal(raw, &fields) != nil {
		return nil, false
	}
	for key, value := range fields {
		var tags []string
		switch key {
		case "argument_integrity":
			tags = []string{"valid", "malformed_json", "non_object_json"}
		case "final_identity":
			tags = []string{"valid", "absent", "empty", "wrong_type"}
		case "provenance":
			tags = []string{"fx_local", "provider_executed"}
		case "call_id", "tool_name", "arguments_json", "provider_result", "provisional_id":
			continue
		default:
			return nil, false
		}
		tag, ok := legacyEnumName(value, tags...)
		if !ok {
			return nil, false
		}
		fields[key], _ = json.Marshal(tag)
	}
	data, err := json.Marshal(fields)
	var call legacyToolCall
	if err != nil || json.Unmarshal(data, &call) != nil {
		return nil, false
	}
	return data, validConversationIdentity(call.ID) && validConversationIdentity(call.Name) &&
		(call.Provisional == nil || validConversationIdentity(*call.Provisional)) &&
		len(call.Args) > 0 && len(call.Args) <= 64<<20 && (call.ProviderResult == nil || len(*call.ProviderResult) <= 64<<20)
}
