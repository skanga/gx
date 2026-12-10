package session

import (
	"encoding/binary"
	"encoding/json"
	"slices"

	"gx/internal/model"
)

func lastUserIndex(messages []model.Message) int {
	for i := len(messages) - 1; i >= 0; i-- {
		if messages[i].Role == "user" {
			return i
		}
	}
	return -1
}

// JournalHistory serializes the closed turns after a compaction.
func (s *Session) JournalHistory() (json.RawMessage, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.encodeEngineTurns(s.state, CheckpointMeta{}, false, journalClosedHistory)
}

// JournalTurn serializes the current turn using the same history codec as
// engine checkpoints. At a request boundary an open turn has no final reply.
func (s *Session) JournalTurn(progress bool, modelName string, step uint64) (json.RawMessage, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.journalTurn(progress, modelName, step, false)
}

func (s *Session) journalTurn(progress bool, modelName string, step uint64, namedImages bool) (json.RawMessage, error) {
	messages := s.state.Messages
	start := lastUserIndex(messages)
	if n := len(s.state.Checkpoints); n > 0 && start >= 0 && s.state.Checkpoints[n-1].End > start && s.state.Checkpoints[n-1].WithinTurn {
		_, retained, err := portableCompaction(s.state)
		if err != nil {
			return nil, err
		}
		messages = retained
		start = lastUserIndex(messages)
	}
	if start < 0 {
		return nil, unsupportedHistory
	}
	msgs := slices.DeleteFunc(slices.Clone(messages[start:]), func(m model.Message) bool { return m.Role == model.HookContextRole && m.Content == resumeNotice })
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
	view := s.state
	view.Messages = msgs
	raw, err := s.encodeEngineTurns(view, CheckpointMeta{}, namedImages, journalSingleTurn)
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

// JournalSnapshot returns nil when pending input or an active turn still
// needs the journal. The SDK owns the cursor and requests the bytes between
// turns, after the append for the end or yield has been acknowledged.
func (s *Session) JournalSnapshot(seq, turn uint64, lastID string, yielded bool, meta CheckpointMeta, modelName string, namedImages bool) ([]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if seq == 0 || seq >= 1<<53 || turn == 0 || turn >= 1<<53 || len(lastID) > 128 {
		return nil, invalidJournalSnapshot
	}
	view := s.state
	if len(view.PendingFollowUps)+len(view.PendingHostSteers)+len(view.PendingEditorInputs)+len(view.PendingSteering) > 0 {
		return nil, nil
	}
	if (view.SuspendedSystem != nil) != yielded || yielded && (!view.TurnYielded || len(s.ambiguousCalls()) != 0) {
		return nil, nil
	}
	version := byte(1)
	var open []byte
	if yielded {
		start := len(view.Messages) - 1
		for start >= 0 && view.Messages[start].Role != "user" {
			start--
		}
		if start < 0 {
			return nil, invalidJournalSnapshot
		}
		if n := len(view.Checkpoints); n > 0 && view.Checkpoints[n-1].End > start {
			return nil, nil
		}
		var step uint64
		if view.UpdateTurn != nil {
			step = view.UpdateTurn.Step
		}
		if modelName == "" {
			modelName = "default"
		}
		progress, err := s.journalTurn(true, modelName, step, namedImages)
		if err != nil {
			return nil, err
		}
		envelope := struct {
			TurnID   string          `json:"turnId,omitempty"`
			Crashes  uint8           `json:"crashes,omitempty"`
			Progress json.RawMessage `json:"progress"`
		}{view.Messages[start].ClientTurnID, view.TurnCrashes, progress}
		open, err = json.Marshal(envelope)
		if err != nil {
			return nil, err
		}
		var payload struct {
			User      checkpointUser
			Execution checkpointExecution
		}
		if err = json.Unmarshal(progress, &payload); err != nil {
			return nil, err
		}
		version = 2
		for _, im := range payload.User.Images {
			if im.Ref != "" || im.Dropped {
				version = 3
			}
		}
		for _, step := range payload.Execution.Steps {
			for _, r := range step.Results {
				for _, im := range r.Images {
					if im.Ref != "" || im.Dropped {
						version = 3
					}
				}
			}
		}
		if payload.Execution.Version >= 11 {
			version = 4
		}
		view.Messages = view.Messages[:start]
		n := len(view.TurnSeals)
		view.Interrupted = n > 0 && view.TurnSeals[n-1].End == start && view.TurnSeals[n-1].Interrupted
	}
	history, err := s.encodeEngineTurns(view, meta, namedImages, binaryHistory)
	if err != nil {
		return nil, err
	}
	size := 22 + len(lastID) + len(history)
	if yielded {
		size += 4 + len(open)
	}
	if size > maxEngineCheckpoint {
		return nil, invalidJournalSnapshot
	}
	out := make([]byte, 0, size)
	out = append(out, "FXSN"...)
	out = append(out, version)
	out = binary.LittleEndian.AppendUint64(out, seq)
	out = binary.LittleEndian.AppendUint64(out, turn)
	out = append(out, byte(len(lastID)))
	out = append(out, lastID...)
	if yielded {
		out = binary.LittleEndian.AppendUint32(out, uint32(len(open)))
		out = append(out, open...)
	}
	return append(out, history...), nil
}
