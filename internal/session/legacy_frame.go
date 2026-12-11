package session

import (
	"bytes"
	"encoding/json"
	"errors"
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
	version := 3
	wire := struct {
		Version *int `json:"schema_version"`
		Seq     uint64
		Stamp   *int64 `json:"timestamp_ms"`
		Event   map[string]json.RawMessage
	}{Version: &version}
	if err := json.Unmarshal(line, &wire); err != nil {
		var syntax *json.SyntaxError
		if errors.As(err, &syntax) {
			return fail("is not valid JSON")
		}
		return fail("is not a valid event")
	}
	if wire.Version == nil || version < 1 || version > 3 || wire.Stamp == nil || *wire.Stamp < 0 || wire.Seq == 0 {
		return fail("is not a valid event")
	}
	if len(wire.Event) != 1 {
		return fail("is not a valid event")
	}
	var frame legacyFrame
	frame.stamp = *wire.Stamp
	for frame.kind, frame.data = range wire.Event {
		// A conversation event has exactly one variant.
	}
	switch frame.kind {
	case "assistant":
		if !validLegacyAssistantFrame(frame.data, version) {
			return fail("is not a valid event")
		}
	case "user", "steering":
		if !validLegacyPromptFrame(frame.kind, frame.data) {
			return fail("is not a valid event")
		}
	case "tool_call":
		if !validLegacyToolCall(frame.data) {
			return fail("is not a valid event")
		}
	case "interrupted":
		var ok bool
		frame.data, ok = normalizeLegacyInterruption(frame.data)
		if !ok {
			return fail("is not a valid event")
		}
	case "tool_result", "turn_completed", "context_checkpoint":
	default:
		return fail("is not a valid event")
	}
	if ordered && wire.Seq != uint64(number) {
		return fail("is out of order")
	}
	return frame, nil
}

// v1 allowed integer enum tags for the terminal reason. Store the name so
// plain inspection, resume, and checkpoint export see the same outcome.
func normalizeLegacyInterruption(raw json.RawMessage) (json.RawMessage, bool) {
	var fields map[string]json.RawMessage
	if !jsonwire.Valid(raw) || !jsonwire.ValidWithinDepth(string(raw), 256) || json.Unmarshal(raw, &fields) != nil {
		return nil, false
	}
	for key := range fields {
		switch key {
		case "reason", "cancellation_origin", "partial_text", "command_replay_ref", "command_replay_bytes", "command_artifact_ref", "files", "turn_summary":
		default:
			return nil, false
		}
	}
	tag := string(fields["reason"])
	if len(tag) > 0 && tag[0] == '"' {
		if json.Unmarshal(fields["reason"], &tag) != nil {
			return nil, false
		}
	}
	if tag != "cancelled" && tag != "failed" {
		tag = strings.TrimPrefix(tag, "+")
		if strings.HasPrefix(tag, "_") || strings.HasSuffix(tag, "_") {
			return nil, false
		}
		value, err := strconv.ParseUint(strings.ReplaceAll(tag, "_", ""), 10, 8)
		if err != nil || value > 1 {
			return nil, false
		}
		fields["reason"] = json.RawMessage(`"cancelled"`)
		if value == 1 {
			fields["reason"] = json.RawMessage(`"failed"`)
		}
	}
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
	if files := fields["files"]; len(files) > 0 && files[0] != '[' {
		return nil, false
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

func validLegacyToolCall(data json.RawMessage) bool {
	// These enum fields default only when absent. An explicit null is invalid.
	integrity, identity, provenance := "valid", "valid", "fx_local"
	call := legacyToolCall{Integrity: &integrity, FinalIdentity: &identity, Provenance: &provenance}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if !jsonwire.Valid(data) || decoder.Decode(&call) != nil || call.Integrity == nil || call.FinalIdentity == nil || call.Provenance == nil {
		return false
	}
	return validConversationIdentity(call.ID) && validConversationIdentity(call.Name) &&
		(call.Provisional == nil || validConversationIdentity(*call.Provisional)) &&
		len(call.Args) > 0 && len(call.Args) <= 64<<20 && (call.ProviderResult == nil || len(*call.ProviderResult) <= 64<<20) &&
		slices.Contains([]string{"valid", "malformed_json", "non_object_json"}, integrity) &&
		slices.Contains([]string{"valid", "absent", "empty", "wrong_type"}, identity) &&
		(provenance == "fx_local" || provenance == "provider_executed")
}
