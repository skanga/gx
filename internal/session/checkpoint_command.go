package session

import (
	"encoding/json"
	"fmt"
	"math"

	"gx/internal/jsonwire"
	"gx/internal/model"
)

// Checkpoints carry result metadata. External output belongs to the original session.
type checkpointCommandDetails struct {
	Terminal                 *checkpointTerminalAction `json:",omitempty"`
	Replay                   *checkpointOutputReplay
	Process                  *checkpointProcess
	Handle                   *string `json:",omitempty"`
	Preview                  *string
	OutputBytes, StoredBytes int
	Truncated                bool
}

type checkpointProcess struct {
	Kind  string `json:"kind"`
	Value *int64 `json:"value"`
}

func (p *checkpointProcess) UnmarshalJSON(raw []byte) error {
	var fields map[string]json.RawMessage
	type plain checkpointProcess
	var parsed plain
	if !jsonwire.ValidWithinDepth(string(raw), 8) || json.Unmarshal(raw, &fields) != nil || !recoveryFields(fields, "kind value") || json.Unmarshal(raw, &parsed) != nil {
		return invalidCheckpoint
	}
	switch parsed.Kind {
	case "timed_out", "output_capture_failed":
		if parsed.Value != nil {
			return invalidCheckpoint
		}
	case "exit_code":
		if parsed.Value == nil {
			return invalidCheckpoint
		}
	case "signal":
		if parsed.Value == nil || *parsed.Value < 0 || *parsed.Value > math.MaxUint32 {
			return invalidCheckpoint
		}
	default:
		return invalidCheckpoint
	}
	*p = checkpointProcess(parsed)
	return nil
}

func (r *checkpointOutputReplay) UnmarshalJSON(raw []byte) error {
	var fields map[string]json.RawMessage
	type plain checkpointOutputReplay
	var parsed plain
	if !jsonwire.Valid(raw) || !jsonwire.ValidWithinDepth(string(raw), 8) || json.Unmarshal(raw, &fields) != nil || json.Unmarshal(raw, &parsed) != nil {
		return invalidCheckpoint
	}
	switch parsed.Kind {
	case "unavailable":
		if !recoveryFields(fields, "kind") {
			return invalidCheckpoint
		}
	case "available":
		if !recoveryFields(fields, "kind handle framed_bytes") || parsed.Handle == nil || parsed.Bytes == nil {
			return invalidCheckpoint
		}
	default:
		return invalidCheckpoint
	}
	*r = checkpointOutputReplay(parsed)
	return nil
}

func processPresentation(m *model.CommandResult) *checkpointProcess {
	if m == nil {
		return nil
	}
	switch {
	case m.TimedOut:
		return &checkpointProcess{Kind: "timed_out"}
	case m.Signal != nil && *m.Signal > 0:
		value := int64(*m.Signal)
		return &checkpointProcess{Kind: "signal", Value: &value}
	case m.ExitCode != nil && *m.ExitCode != 0:
		value := int64(*m.ExitCode)
		return &checkpointProcess{Kind: "exit_code", Value: &value}
	case m.OutputIncomplete:
		return &checkpointProcess{Kind: "output_capture_failed"}
	}
	return nil
}

func (op Operation) CommandProcessLabel() string {
	var p *checkpointProcess
	if op.CheckpointCommand != nil {
		p = op.CheckpointCommand.Process
	} else {
		p = processPresentation(op.CommandResult)
	}
	if p == nil {
		return ""
	}
	switch p.Kind {
	case "exit_code":
		return fmt.Sprintf("exit code %d", *p.Value)
	case "signal":
		return fmt.Sprintf("signal %d", *p.Value)
	case "timed_out":
		return "timed out"
	default:
		return "output capture failed"
	}
}
