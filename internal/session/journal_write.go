package session

import (
	"encoding/json"
	"slices"

	"gx/internal/model"
)

// JournalTurn serializes the current turn using the same history codec as
// engine checkpoints. At a request boundary an open turn has no final reply.
func (s *Session) JournalTurn(progress bool, modelName string, step uint64) (json.RawMessage, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	start := len(s.state.Messages) - 1
	for start >= 0 && s.state.Messages[start].Role != "user" {
		start--
	}
	if start < 0 {
		return nil, unsupportedHistory
	}
	msgs := slices.DeleteFunc(slices.Clone(s.state.Messages[start:]), func(m model.Message) bool { return m.Role == model.HookContextRole && m.Content == resumeNotice })
	var partial string
	state := "none"
	if progress {
		last := msgs[len(msgs)-1]
		partial = last.InterruptedReply
		if len(last.Calls) > 0 {
			partial = last.Content
			state = "uncertain"
			msgs = msgs[:len(msgs)-1]
		}
		msgs = append(msgs, model.Message{Role: "assistant"})
	}
	raw, err := s.encodeEngineTurns(msgs, CheckpointMeta{}, false, true)
	if err != nil || !progress {
		return raw, err
	}
	var turn checkpointTurn
	if err = json.Unmarshal(raw, &turn); err != nil {
		return nil, err
	}
	return json.Marshal(map[string]any{
		"version": 1, "turn_id": 1, "user": turn.User, "assistant_source": partial, "execution": turn.Execution,
		"cause": "network_interrupted", "action": "retrying_request", "tool_state": state, "route_model": modelName,
		"requested_fast_mode": false, "fast_mode": false, "max_provider_attempts": max(65536, step+1),
		"consumed_provider_attempts": step, "outstanding_reservation": false,
	})
}

// JournalCrashes returns the count after the worker claims a recovered turn.
func (s *Session) JournalCrashes() uint8 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.state.TurnCrashes
}

func JournalToolResult(call model.Call, status string, record ToolResultRecord) map[string]any {
	result := map[string]any{"id": call.ID, "name": call.Name, "status": "success", "output": record.ModelOutput(status)}
	if status != "completed" {
		result["status"] = "failure"
	}
	if len(record.Images) > 0 {
		result["images"] = storedToolImages(record.Images)
	}
	return result
}
