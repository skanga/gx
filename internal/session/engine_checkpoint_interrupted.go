package session

import (
	"encoding/json"
	"slices"

	"gx/internal/jsonwire"
	"gx/internal/model"
)

type checkpointInterruption struct {
	Call      *checkpointCall             `json:"tool_call"`
	Completed []string                    `json:"completed_tool_names"`
	Reason    string                      `json:"terminal_reason"`
	Origin    string                      `json:"cancellation_origin,omitempty"`
	Command   *checkpointCancelledCommand `json:"cancelled_command,omitempty"`
}

// An interrupted turn distinguishes an absent partial response from an empty one.
func (t checkpointTurn) MarshalJSON() ([]byte, error) {
	type plain checkpointTurn
	if t.Kind == "interrupted" {
		return json.Marshal(struct {
			plain
			Assistant *string `json:"assistant"`
		}{plain(t), t.Assistant})
	}
	return json.Marshal(plain(t))
}

func interruptedCheckpointCall(msgs []model.Message, i int, op Operation) bool {
	if msgs[i].InterruptedTool {
		return true
	}
	if i+1 == len(msgs) || msgs[i+1].Role == "user" {
		return true
	}
	return (op.Status == "cancelled" || op.Status == "uncertain") && (i+2 == len(msgs) || msgs[i+2].Role == "user")
}

func (t *checkpointTurn) setInterruption(user, last model.Message, pending *checkpointCall, partial string) {
	t.Kind = "interrupted"
	t.checkpointInterruption = &checkpointInterruption{Call: pending, Completed: []string{}, Reason: "cancelled"}
	if last.TurnSummary != nil && last.TurnSummary.CancellationOrigin == "compaction" {
		t.Origin = "compaction"
	}
	if d := user.InterruptionDetails; d != nil {
		if d.TerminalReason != "" {
			t.Reason = d.TerminalReason
		}
		t.Completed = append(t.Completed, d.CompletedTools...)
		if d.EmptyReply {
			t.Assistant = new(string)
		}
	} else if !user.ImportedInterruption {
		for _, step := range t.Execution.Steps {
			for _, c := range step.Calls {
				t.Completed = append(t.Completed, c.Name)
			}
		}
	}
	if partial != "" {
		t.Assistant = &partial
	}
}

func (t *checkpointTurn) validateInterruption() error {
	if t.checkpointInterruption == nil || t.Completed == nil || t.Replay != nil || !slices.Contains([]string{"", "cancelled", "failed"}, t.Reason) || !slices.Contains([]string{"", "turn", "compaction"}, t.Origin) {
		return invalidCheckpoint
	}
	if t.Reason == "" {
		t.Reason = "cancelled"
	}
	if t.Command != nil && (t.Call == nil || t.Reason != "cancelled" || !t.Call.isCapturedCommand() || !t.Command.valid()) {
		return invalidCheckpoint
	}
	if c := t.Call; c != nil {
		if c.ID == "" || c.Name == "" || !json.Valid([]byte(c.Arguments)) {
			return invalidCheckpoint
		}
	}
	return nil
}

func (t *checkpointTurn) restoreInterruption(messages *[]model.Message, start int, ops *[]Operation, calls map[string]model.Call) error {
	msgs := *messages
	u := &msgs[start]
	u.ImportedInterruption = true
	u.InterruptionDetails = &model.InterruptionDetails{TerminalReason: t.Reason, CompletedTools: t.Completed, EmptyReply: t.Assistant != nil && *t.Assistant == ""}
	partial := ""
	if t.Assistant != nil {
		partial = *t.Assistant
	}
	if c := t.Call; c != nil {
		if _, ok := calls[c.ID]; ok {
			return invalidCheckpoint
		}
		call := model.Call{ID: c.ID, Name: c.Name, Arguments: c.Arguments}
		calls[c.ID] = call
		saved := &legacyToolResult{CheckpointCommand: t.Command, CancelledCommand: t.Command != nil}
		if c.ProviderResult != nil {
			saved.ProviderResult, _ = json.Marshal(*c.ProviderResult)
		}
		if t.Command != nil && t.Command.Replay != nil && t.Command.Replay.Handle != nil {
			saved.Replay = string(*t.Command.Replay.Handle)
		}
		op, result := interruptedToolResult(call, saved)
		*ops = append(*ops, op)
		msgs = append(msgs, model.Message{Role: "assistant", Content: partial, Calls: []model.Call{call}, InterruptedTool: true}, result)
	} else {
		msgs[len(msgs)-1].InterruptedReply = partial
	}
	if t.Origin == "compaction" {
		msgs[len(msgs)-1].TurnSummary = &model.TurnSummary{CancellationOrigin: t.Origin}
	}
	*messages = msgs
	return nil
}

// The portable record names captured output. The original session owns its bytes.
type checkpointCancelledCommand struct {
	Replay   *checkpointOutputReplay `json:"output_replay"`
	Artifact *string                 `json:"command_artifact_handle"`
}
type checkpointOutputReplay struct {
	Kind   string                `json:"kind"`
	Handle *jsonwire.DurableText `json:"handle,omitempty"`
	Bytes  *uint64               `json:"framed_bytes,omitempty"`
}

func (c checkpointCancelledCommand) valid() bool {
	r := c.Replay
	if r == nil {
		return true
	}
	if r.Kind == "unavailable" {
		return r.Handle == nil && r.Bytes == nil
	}
	return r.Kind == "available" && r.Handle != nil && r.Bytes != nil
}

func (c checkpointCall) isCapturedCommand() bool {
	if c.Name == "run_command" {
		return true
	}
	var args struct {
		Action string
		TTY    *bool
	}
	if json.Unmarshal([]byte(c.Arguments), &args) != nil {
		return false
	}
	return c.Name == "terminal" && args.Action == "exec" || c.Name == "shell" && args.Action == "run" && (args.TTY == nil || !*args.TTY)
}

// fx saves the settled part of an interrupted batch as an execution step and
// the active call separately. gx's recovery ledger also records calls that
// were queued behind the active call and never started.
func splitStoppedBatches(messages []model.Message, ops map[string]Operation, interrupted bool) ([]model.Message, error) {
	var out []model.Message
	from := 0
	for i, req := range messages {
		if len(req.Calls) < 2 {
			continue
		}
		end := i + 1
		for end < len(messages) && messages[end].Role == "tool" {
			end++
		}
		if end == len(messages) && !interrupted || end < len(messages) && messages[end].Role != "user" {
			continue
		}
		hasStopped := false
		for _, c := range req.Calls {
			op := ops[c.ID]
			if op.Status == "uncertain" || op.Status == "started" || op.Status == "cancelled" {
				hasStopped = true
				break
			}
		}
		if !hasStopped {
			continue
		}
		results := make(map[string]model.Message)
		for _, m := range messages[i+1 : end] {
			if _, exists := results[m.ToolCallID]; exists {
				return nil, invalidCheckpoint
			}
			results[m.ToolCallID] = m
		}
		var finished []model.Call
		settled := make(map[string]bool)
		var active *model.Call
		for _, c := range req.Calls {
			result, ok := results[c.ID]
			delete(results, c.ID)
			op := ops[c.ID]
			switch {
			case op.Status == "cancelled" && op.Result == "Interrupted before execution.", !ok && op.Status == "":
				// Recovery established that this call was never dispatched.
			case op.Status == "cancelled" || op.Status == "uncertain" || op.Status == "started":
				// FXCP records the first cancelled call of a parallel group.
				// The local session retains every outstanding execution ID.
				if active == nil {
					active = &c
				}
			case ok:
				finished = append(finished, c)
				settled[c.ID] = true
				continue
			default:
				return nil, unsupportedHistory
			}
			if result.RuntimeUpdate != "" || len(result.BoundaryNotes) > 0 || len(result.Images) > 0 {
				return nil, unsupportedHistory
			}
		}
		if len(results) > 0 {
			return nil, invalidCheckpoint
		}
		out = append(out, messages[from:i]...)
		partial := req.Content
		if len(finished) > 0 {
			req.Calls = finished
			req.Gateway, req.Codex, req.Chat, req.Gemini, req.Anthropic = nil, nil, nil, nil, nil
			out = append(out, req)
			for _, m := range messages[i+1 : end] {
				if settled[m.ToolCallID] {
					out = append(out, m)
				}
			}
			partial = ""
		}
		if active != nil {
			out = append(out, model.Message{Role: "assistant", Content: partial, Calls: []model.Call{*active}, InterruptedTool: true})
		}
		if len(out) == 0 {
			return nil, invalidCheckpoint
		}
		last := messages[end-1]
		if active == nil && len(finished) == 0 && partial != "" {
			out[len(out)-1].InterruptedReply = partial
		}
		if last.InterruptedReply != "" {
			out[len(out)-1].InterruptedReply = last.InterruptedReply
		}
		if last.TurnSummary != nil {
			out[len(out)-1].TurnSummary = last.TurnSummary
		}
		from = end
	}
	if from == 0 {
		return messages, nil
	}
	return append(out, messages[from:]...), nil
}
