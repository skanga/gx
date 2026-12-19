package session

import (
	"encoding/json"
	"fmt"
	"math"

	"gx/internal/jsonwire"
)

type checkpointTerminalOutcome struct {
	Kind  string `json:"kind"`
	Value *int64 `json:"value"`
}

type checkpointTerminalAction struct {
	Kind    string                     `json:"kind"`
	Code    string                     `json:"code,omitempty"`
	Outcome *checkpointTerminalOutcome `json:"outcome,omitempty"`
}

var terminalFailureDetails = map[string]string{
	"invalid_request":              "invalid request",
	"path_outside_workspace":       "path is outside the workspace",
	"unsupported_host":             "terminal host is unavailable",
	"shell_unavailable":            "terminal shell is unavailable",
	"pty_unavailable":              "terminal PTY is unavailable",
	"startup_failed":               "terminal startup failed",
	"process_identity_unavailable": "terminal process identity is unavailable",
	"session_lost":                 "terminal session was lost",
	"session_not_found":            "terminal session not found",
	"invalid_lifecycle":            "terminal session is in an invalid lifecycle state",
	"authority_denied":             "terminal authority denied",
	"authority_retired":            "saved terminal authority is from an older fx version; start a new terminal",
	"lease_conflict":               "terminal control lease conflict",
	"cursor_gap":                   "terminal output cursor gap",
	"screen_unavailable":           "terminal screen is unavailable",
	"protocol_incompatible":        "terminal protocol is incompatible",
	"capacity_exceeded":            "terminal capacity exceeded",
	"cancelled":                    "terminal action was cancelled",
}

func (a *checkpointTerminalAction) UnmarshalJSON(raw []byte) error {
	type plain checkpointTerminalAction
	var parsed plain
	var fields map[string]json.RawMessage
	if !jsonwire.Valid(raw) || !jsonwire.ValidWithinDepth(string(raw), 8) || json.Unmarshal(raw, &fields) != nil || json.Unmarshal(raw, &parsed) != nil {
		return invalidCheckpoint
	}
	switch parsed.Kind {
	case "failed":
		if !recoveryFields(fields, "kind code") || terminalFailureDetails[parsed.Code] == "" {
			return invalidCheckpoint
		}
	case "returned":
		if !recoveryFields(fields, "kind outcome") || parsed.Outcome == nil {
			return invalidCheckpoint
		}
		var outcomeFields map[string]json.RawMessage
		if json.Unmarshal(fields["outcome"], &outcomeFields) != nil || !recoveryFields(outcomeFields, "kind value") {
			return invalidCheckpoint
		}
		r := parsed.Outcome
		switch r.Kind {
		case "started", "condition_met", "safety_ceiling", "cancelled":
			if r.Value != nil {
				return invalidCheckpoint
			}
		case "exited":
			if r.Value == nil || *r.Value < math.MinInt32 || *r.Value > math.MaxInt32 {
				return invalidCheckpoint
			}
		case "signal":
			if r.Value == nil || *r.Value < 0 || *r.Value > math.MaxUint32 {
				return invalidCheckpoint
			}
		default:
			return invalidCheckpoint
		}
	default:
		return invalidCheckpoint
	}
	*a = checkpointTerminalAction(parsed)
	return nil
}

func (op Operation) TerminalActionLabel() string {
	if op.CheckpointCommand == nil || op.CheckpointCommand.Terminal == nil {
		return ""
	}
	a := op.CheckpointCommand.Terminal
	if a.Kind == "failed" {
		if a.Code == "cancelled" {
			return "Cancelled"
		}
		return "Failed · " + terminalFailureDetails[a.Code]
	}
	switch r := a.Outcome; r.Kind {
	case "started":
		return "Started"
	case "condition_met":
		return "Condition met"
	case "safety_ceiling":
		return "Wait limit reached"
	case "cancelled":
		return "Cancelled"
	case "exited":
		return fmt.Sprintf("Exited %d", *r.Value)
	case "signal":
		return fmt.Sprintf("Terminated by signal %d", *r.Value)
	}
	return ""
}
