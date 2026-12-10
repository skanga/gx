package session

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"

	"gx/internal/model"
)

type journalTail struct {
	history                []journalHistoryEdit
	inputs                 []journalInput
	inputIndex             map[string]int
	lastID                 *string
	progressVersion        byte
	seq, turn, progressSeq uint64
	replacementSeq         uint64
	elidedResults          map[string]bool
	open                   journalEnvelope
	calls                  []checkpointCall
	results                map[string]checkpointResult
	yielded, named         bool
}
type journalHistoryEdit struct {
	turns   []checkpointTurn
	replace bool
}

type journalEvent struct {
	V, Seq, Turn         uint64
	Type, AnsweredID     string
	Data, TurnID, Inputs json.RawMessage
	Base                 *uint64
}

func (t *journalTail) replay(records [][]byte) error {
	total := 0
	for _, raw := range records {
		total += len(raw)
		var record struct {
			Format string
			Events []journalEvent
		}
		if total > maxEngineCheckpoint {
			return errors.New("libfx journal is too large")
		}
		if json.Unmarshal(raw, &record) != nil || record.Format != "libfx-journal-v1" || record.Events == nil {
			return invalidJournalSnapshot
		}
		for _, e := range record.Events {
			if e.V > 5 {
				return ErrNewerEngineFormat
			}
			if e.V == 0 {
				return invalidJournalSnapshot
			}
			if e.Seq != t.seq+1 || e.Turn != t.turn {
				return errors.New("libfx journal events are out of order")
			}
			if e.V == 1 && (e.Base != nil || e.Type == "tool_result") || e.Base != nil && e.Type != "turn_progress" {
				return invalidJournalSnapshot
			}
			if err := t.apply(e); err != nil {
				return err
			}
			t.seq = e.Seq
			t.named = t.named || e.V >= 3
		}
	}
	return nil
}

func (t *journalTail) apply(e journalEvent) error {
	t.yielded = false
	switch e.Type {
	case "tool_intent", "tool_result", "turn_resumed", "turn_yielded":
		if t.open.Progress == nil {
			return invalidJournalSnapshot
		}
	}
	switch e.Type {
	case "history_replaced":
		var history []checkpointTurn
		if json.Unmarshal(e.Data, &history) != nil || history == nil {
			return invalidJournalSnapshot
		}
		if len(history) > 1024 {
			return journalTooManyTurns
		}
		t.history = append(t.history, journalHistoryEdit{turns: history, replace: true})
		if len(history) > 0 && history[0].Kind == "compacted_summary" && t.open.Progress != nil {
			t.replacementSeq = e.Seq
		}
	case "input_accepted":
		kind := "steer"
		wire := struct {
			ID, Text string
			Kind     *string
		}{Kind: &kind}
		if json.Unmarshal(e.Data, &wire) != nil || wire.Kind == nil || wire.ID == "" || wire.Text == "" || (kind != "steer" && kind != "follow_up") {
			return invalidJournalSnapshot
		}
		input := journalInput{ID: wire.ID, Text: wire.Text, Kind: kind}
		if _, ok := t.inputIndex[input.ID]; ok {
			return invalidJournalSnapshot
		}
		if t.inputIndex == nil {
			t.inputIndex = make(map[string]int)
		}
		t.inputIndex[input.ID] = len(t.inputs)
		t.inputs = append(t.inputs, input)
	case "input_withdrawn":
		var input struct{ ID string }
		if json.Unmarshal(e.Data, &input) != nil {
			return invalidJournalSnapshot
		}
		return t.consumeInput(input.ID)
	case "turn_committed", "turn_progress_cleared":
		if e.Type == "turn_committed" {
			var saved checkpointTurn
			if json.Unmarshal(e.Data, &saved) != nil {
				return invalidJournalSnapshot
			}
			replaces := saved.Kind == "compacted_summary" && saved.CompactedSummary != nil && (strings.HasPrefix(saved.Summary, "fx-compactor-v1\n") || strings.HasPrefix(saved.Summary, "<context_handoff>"))
			t.history = append(t.history, journalHistoryEdit{turns: []checkpointTurn{saved}, replace: replaces})
			t.turn++
		} else if e.Data != nil {
			return invalidJournalSnapshot
		}
		var last string
		if t.open.TurnID != nil && (json.Unmarshal(t.open.TurnID, &last) != nil || len(last) == 0 || len(last) > 128) {
			return invalidJournalSnapshot
		}
		t.lastID = &last
		t.open = journalEnvelope{}
		t.progressSeq = 0
		t.progressVersion = 0
		t.inputs = slices.DeleteFunc(t.inputs, func(input journalInput) bool { return input.Kind != "follow_up" || input.consumed })
		clear(t.inputIndex)
		for i, input := range t.inputs {
			t.inputIndex[input.ID] = i
		}
		t.calls = nil
		t.results = nil
		t.elidedResults = nil
	case "turn_progress":
		t.progressVersion = 4
		if len(e.Data) == 0 || e.Data[0] != '{' && string(e.Data) != "null" {
			return invalidJournalSnapshot
		}
		if e.Base != nil {
			if t.progressSeq == 0 || *e.Base != t.progressSeq {
				return invalidJournalSnapshot
			}
			if string(e.Data) != "null" {
				merged, err := mergeJournalProgress(t.open.Progress, e.Data)
				if err != nil {
					return err
				}
				e.Data = merged
			}
		} else if t.open.Progress == nil {
			t.open.TurnID = e.TurnID
		}
		// A replacement with a full progress record installs both sides of
		// the compaction cut. The progress owns the retained tool steps.
		if t.replacementSeq != 0 && e.Seq == t.replacementSeq+1 && e.Base == nil {
			t.calls = slices.DeleteFunc(t.calls, func(call checkpointCall) bool {
				_, finished := t.results[call.ID]
				return finished || t.elidedResults[call.ID]
			})
			t.results = nil
			t.elidedResults = nil
		}
		t.open.Progress = e.Data
		t.progressSeq = e.Seq
		if e.Inputs != nil {
			var ids []string
			if json.Unmarshal(e.Inputs, &ids) != nil || ids == nil {
				return invalidJournalSnapshot
			}
			for _, id := range ids {
				if err := t.consumeInput(id); err != nil {
					return err
				}
			}
		}
	case "tool_intent":
		var calls []checkpointCall
		if json.Unmarshal(e.Data, &calls) != nil || len(calls) == 0 {
			return invalidJournalSnapshot
		}
		for _, c := range calls {
			if c.ID == "" || c.Name == "" || !json.Valid([]byte(c.Arguments)) {
				return invalidJournalSnapshot
			}
		}
		t.calls = append(t.calls, calls...)
	case "tool_result":
		if string(e.Data) == "null" {
			if e.AnsweredID != "" {
				if t.elidedResults == nil {
					t.elidedResults = make(map[string]bool)
				}
				t.elidedResults[e.AnsweredID] = true
			}
			return nil
		}
		var r struct {
			ID, Name, Status string
			Output           *string
			Images           []storedToolImage
		}
		if json.Unmarshal(e.Data, &r) != nil || r.ID == "" || r.Name == "" || r.Output == nil || (r.Status != "success" && r.Status != "failure") {
			return invalidJournalSnapshot
		}
		for _, c := range t.calls {
			if c.ID != r.ID {
				continue
			}
			if t.results == nil {
				t.results = make(map[string]checkpointResult)
			}
			if _, ok := t.results[r.ID]; !ok {
				n := len(*r.Output)
				t.results[r.ID] = checkpointResult{ID: r.ID, Name: r.Name, Status: r.Status, Output: r.Output, Images: r.Images, OutputBytes: n, StoredBytes: n}
			}
			break
		}
	case "turn_yielded":
		if e.Data != nil {
			return invalidJournalSnapshot
		}
		t.yielded = true
	case "turn_resumed":
		var info struct{ Crashes *uint8 }
		if json.Unmarshal(e.Data, &info) != nil || info.Crashes == nil {
			return invalidJournalSnapshot
		}
		t.open.Crashes, _ = json.Marshal(*info.Crashes)
	default:
		return invalidJournalSnapshot
	}
	return nil
}

type journalInput struct {
	ID, Text, Kind string
	consumed       bool
}

func (t *journalTail) consumeInput(id string) error {
	i, ok := t.inputIndex[id]
	if !ok || t.inputs[i].consumed {
		return invalidJournalSnapshot
	}
	t.inputs[i].consumed = true
	return nil
}

func mergeJournalProgress(base, delta json.RawMessage) (json.RawMessage, error) {
	type object = map[string]json.RawMessage
	var old, next, priorExec, nextExec object
	if json.Unmarshal(base, &old) != nil || json.Unmarshal(delta, &next) != nil || next["user"] != nil || old["user"] == nil || json.Unmarshal(old["execution"], &priorExec) != nil || json.Unmarshal(next["execution"], &nextExec) != nil {
		return nil, invalidJournalSnapshot
	}
	for _, key := range []string{"tool_steps", "files", "steering"} {
		var a, b []json.RawMessage
		if json.Unmarshal(priorExec[key], &a) != nil || a == nil || json.Unmarshal(nextExec[key], &b) != nil || b == nil {
			return nil, invalidJournalSnapshot
		}
		nextExec[key], _ = json.Marshal(append(a, b...))
	}
	next["execution"], _ = json.Marshal(nextExec)
	next["user"] = old["user"]
	return json.Marshal(next)
}

func (t *journalTail) addOutstanding(open *journalOpenTurn, images *checkpointImageResolver) error {
	seen := map[string]bool{}
	for _, m := range open.messages {
		for _, c := range m.Calls {
			seen[c.ID] = true
		}
	}
	step := checkpointStep{}
	for _, c := range t.calls {
		if seen[c.ID] {
			continue
		}
		seen[c.ID] = true
		step.Calls = append(step.Calls, c)
		r, ok := t.results[c.ID]
		if !ok {
			out := unfinishedToolResult
			r = checkpointResult{ID: c.ID, Name: c.Name, Status: "failure", Output: &out, OutputBytes: len(out), StoredBytes: len(out)}
		}
		step.Results = append(step.Results, r)
	}
	if len(step.Calls) == 0 {
		return nil
	}
	last := &open.messages[len(open.messages)-1]
	step.Assistant = &last.InterruptedReply
	msgs, ops, err := step.messages(make(map[string]model.Call), images)
	if err != nil {
		return err
	}
	for i := range ops {
		if _, ok := t.results[ops[i].Call.ID]; !ok {
			ops[i].Status = "uncertain"
		}
	}
	last.InterruptedReply = ""
	open.messages = append(open.messages, msgs...)
	open.operations = append(open.operations, ops...)
	return nil
}
