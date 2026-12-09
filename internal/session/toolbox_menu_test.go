package session

import (
	"gx/internal/model"
	"testing"
)

func TestToolboxChangeAfterInTurnCompaction(t *testing.T) {
	s := NewEphemeral(t.TempDir())
	note := func() string { return "toolbox changed" }
	first := model.ToolboxMenu{Text: "original menu", EntriesHash: 1}
	changed := model.ToolboxMenu{Text: "replacement", EntriesHash: 2}
	requireOK(t, s.BeginTurn(model.Message{Role: "user", Content: "first"}, "", false))
	requireOK(t, s.PrepareToolboxMenu(first, note))
	requireOK(t, s.AppendReply(model.Message{Role: "assistant", Content: "one"}))
	requireOK(t, s.BeginTurn(model.Message{Role: "user", Content: "second"}, "", false))
	requireOK(t, s.PrepareToolboxMenu(changed, note))
	requireOK(t, s.Append(model.Message{Role: "assistant", Calls: []model.Call{{ID: "old", Name: "read_file", Arguments: "{}"}}}))
	requireOK(t, s.Append(model.Message{Role: "tool", ToolCallID: "old", Content: "result"}))
	requireOK(t, s.SaveCheckpoint(0, len(s.Messages()), "handoff", CompactionFollowUp{}, ""))
	requireOK(t, s.PrepareToolboxMenu(changed, note))
	requireOK(t, s.PrepareToolboxMenu(changed, note))
	requireOK(t, s.AppendReply(model.Message{Role: "assistant", Content: "two"}))
	verify := func(s *Session) {
		t.Helper()
		requireOK(t, s.BeginTurn(model.Message{Role: "user", Content: "third"}, "", false))
		requireOK(t, s.PrepareToolboxMenu(changed, note))
		count := 0
		for _, m := range s.ContextMessages() {
			if m.Role == "system" && m.Content == note() {
				count++
			}
		}
		if count != 1 {
			t.Fatalf("got %d visible change notes", count)
		}
		if menu, ok := s.SavedToolboxText(); !ok || menu != first.Text {
			t.Fatalf("restored menu %q", menu)
		}
	}
	data, err := s.EngineCheckpoint()
	requireOK(t, err)
	verify(s)
	restored := NewEphemeral(t.TempDir())
	requireOK(t, restored.RestoreEngineCheckpoint(data))
	verify(restored)
}
