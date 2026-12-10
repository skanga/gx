package session

import (
	"encoding/json"
	"errors"
	"fmt"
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
		var reply struct {
			Text   *string
			Replay json.RawMessage `json:"provider_replay"`
		}
		if json.Unmarshal(frame.data, &reply) != nil || reply.Text == nil {
			return fail("is not a valid event")
		}
		if version == 1 && (*reply.Text == "" || (len(reply.Replay) > 0 && string(reply.Replay) != "null")) {
			return fail("is not a valid event")
		}
	case "user", "tool_call", "tool_result", "steering", "turn_completed", "interrupted", "context_checkpoint":
	default:
		return fail("is not a valid event")
	}
	if ordered && wire.Seq != uint64(number) {
		return fail("is out of order")
	}
	return frame, nil
}
