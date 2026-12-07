package session

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"gx/internal/model"
)

func TestCompactionFollowUpSelectsMissedTurnAndNeighbors(t *testing.T) {
	s := NewEphemeral(t.TempDir())
	var turns strings.Builder
	for i := 1; i <= 7; i++ {
		id := fmt.Sprint(i)
		s.state.Messages = append(s.state.Messages, model.Message{Role: "user", Content: "raw prompt " + id}, model.Message{Role: "assistant", Calls: []model.Call{{ID: id, Name: "read_file", Arguments: "{}"}}}, model.Message{Role: "tool", Content: "raw output " + id, ToolCallID: id}, model.Message{Role: "assistant", Content: "done"})
		if i != 4 {
			fmt.Fprintf(&turns, "Turn %d\nIn between: existing note %d\n", i, i)
		}
	}
	end := len(s.state.Messages)
	follow := s.CompactionFollowUp(0, end, turns.String())
	if len(follow.missing) != 1 || !follow.missing[4] {
		t.Fatal(follow)
	}
	for i := 1; i <= 7; i++ {
		if got := strings.Contains(follow.Prompt, fmt.Sprintf("raw prompt %d", i)); got != (i >= 2 && i <= 6) {
			t.Fatalf("unexpected neighborhood: %s", follow.Prompt)
		}
	}
	extra := "Turn 3\nIn between: override primary\nTurn 4\nIn between: missing note"
	if err := s.SaveCheckpoint(0, end, turns.String(), follow, extra); err != nil {
		t.Fatal(err)
	}
	notes := s.state.Checkpoints[0].WorkNotes
	if notes[3] != "existing note 3" || notes[4] != "missing note" {
		t.Fatal(notes)
	}
}

func TestCompactionFollowUpForFoldOnly(t *testing.T) {
	s := &Session{state: snapshot{Checkpoints: []Checkpoint{{End: 2, Notes: "earlier durable summary"}}, Messages: []model.Message{
		{Role: "user", Content: "older prompt"}, {Role: "assistant", Content: "older reply"}, {Role: "user", Content: "unrelated new prompt"}, {Role: "assistant", Content: "new reply"},
	}}}
	follow := s.CompactionFollowUp(2, 4, "Work summary: handled the prompt.")
	if !follow.earlier || len(follow.missing) != 0 || !strings.Contains(follow.Prompt, "earlier durable summary") || strings.Contains(follow.Prompt, "unrelated new prompt") {
		t.Fatal(follow)
	}
	if plan := s.CompactionFollowUp(2, 4, "Earlier: older work summarized here."); plan.Prompt != "" {
		t.Fatal(plan)
	}
}

func TestGatewayCheckpointAfterSteeringNeedsCompletedBatch(t *testing.T) {
	s := NewEphemeral(t.TempDir())
	s.state.Messages = []model.Message{
		{Role: "user", Content: "continue"},
		{Role: "assistant", Calls: []model.Call{{ID: "one"}}}, {Role: "tool", ToolCallID: "one"},
		{Role: "assistant", Calls: []model.Call{{ID: "two"}, {ID: "three"}}}, {Role: "tool", ToolCallID: "two"},
	}
	if _, _, prefix := s.ProviderCompactionWindow(1); len(prefix) != 0 {
		t.Fatal("incomplete tool batch was eligible for compaction")
	}
	s.state.Messages = append(s.state.Messages, model.Message{Role: "tool", ToolCallID: "three"}, model.Message{Role: "steering", Content: "use blue"}, model.Message{Role: model.HookContextRole, Content: "hook note"})
	start, end, prefix := s.ProviderCompactionWindow(1)
	if start != 0 || end != len(s.state.Messages) || len(prefix) != end || !strings.Contains(prefix[end-2].Content, "use blue") || prefix[end-1].Content != "hook note" {
		t.Fatalf("wrong checkpoint prefix: %d..%d, %v", start, end, prefix)
	}
	block := &model.GatewayReplay{Model: "openai/gpt-6", Parts: []json.RawMessage{json.RawMessage(`{"type":"custom","kind":"openai.compaction","providerOptions":{"openai":{"itemId":"cmp_1"}}}`)}}
	if err := s.SaveGatewayCheckpoint(start, end, model.Message{Role: "assistant", Gateway: block}); err != nil {
		t.Fatal(err)
	}
	history := checkpointHistory(s.state)
	if len(history) != 2 || history[0].Gateway == nil || history[1].Content != "continue" {
		t.Fatalf("unexpected retained messages: %v", history)
	}
}
