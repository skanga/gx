package session

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"runtime"
	"unicode/utf8"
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
	case "tool_call", "tool_result", "turn_completed", "interrupted", "context_checkpoint":
	default:
		return fail("is not a valid event")
	}
	if ordered && wire.Seq != uint64(number) {
		return fail("is out of order")
	}
	return frame, nil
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
		if json.Unmarshal(raw, &work) != nil || work != nil && !validConversationWorkID(*work) {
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

func validConversationWorkID(id string) bool {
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
