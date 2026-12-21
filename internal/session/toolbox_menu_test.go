package session

import (
	"strings"
	"testing"

	"gx/internal/model"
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

func TestFXJournalToolboxMenu(t *testing.T) {
	root, repo := t.TempDir(), t.TempDir()
	const id = "ToolboxRoot01"
	fxFamilyFixture(t, root, repo)(id, "root", "",
		`"kind":"turn_started","turn":1`,
		`"kind":"item","turn":1,"type":"user","data":{"text":"first","images":[]}`,
		`"kind":"item","turn":1,"type":"toolbox_menu","data":{"text":"saved toolbox","entries_hash":18446744073709551613}`,
		`"kind":"item","turn":1,"type":"assistant","data":{"text":"one"}`,
		`"kind":"item","turn":1,"type":"turn_end","data":{"files":[]}`,
		`"kind":"turn_committed","turn":1`,
		`"kind":"turn_started","turn":2`,
		`"kind":"item","turn":2,"type":"user","data":{"text":"second","images":[]}`,
		`"kind":"item","turn":2,"type":"context_note","data":{"text":"new menu","sources":[]}`,
		`"kind":"item","turn":2,"type":"toolbox_noted","data":{"entries_hash":9007199254740993,"compaction_count":0}`,
		`"kind":"item","turn":2,"type":"assistant","data":{"text":"two"}`,
		`"kind":"item","turn":2,"type":"turn_end","data":{"files":[]}`,
		`"kind":"turn_committed","turn":2`)
	s, err := OpenStoredID(root, repo, id)
	requireOK(t, err)
	defer s.Close()
	for range 2 {
		msgs := s.Messages()
		if len(msgs) != 4 || msgs[0].ToolboxMenu == nil || msgs[0].ToolboxMenu.EntriesHash != 18446744073709551613 || msgs[2].ToolboxNoted == nil || msgs[2].ToolboxNoted.EntriesHash != 9007199254740993 {
			t.Fatalf("journal settings: %+v", msgs)
		}
		h := s.ContextMessages()
		if len(h) != 5 || h[3].Role != "system" || h[3].Content != "new menu" {
			t.Fatalf("journal note: %+v", h)
		}
		b, err := s.EngineCheckpoint()
		requireOK(t, err)
		s = NewEphemeral(repo)
		requireOK(t, s.RestoreEngineCheckpoint(b))
	}
}

func TestResumeSkipsOversizedToolboxMenu(t *testing.T) {
	large := model.ToolboxMenu{Text: strings.Repeat("x", model.MaxToolboxMenuBytes+model.MaxToolboxLeadBytes+1)}
	for _, cut := range []bool{false, true} {
		s := NewEphemeral(t.TempDir())
		requireOK(t, s.Append(model.Message{Role: "user", Content: "old", ToolboxMenu: &large}))
		requireOK(t, s.AppendReply(model.Message{Role: "assistant", Content: "done"}))
		if cut {
			requireOK(t, s.SaveCheckpoint(0, 2, "summary", CompactionFollowUp{}, ""))
		}
		requireOK(t, s.BeginTurn(model.Message{Role: "user", Content: "new"}, "", false))
		requireOK(t, s.PrepareToolboxMenu(model.ToolboxMenu{Text: "replacement", EntriesHash: 1}, func() string { t.Fatal("unexpected change note"); return "" }))
		if menu, ok := s.SavedToolboxText(); !ok || menu != "replacement" {
			t.Fatalf("recovered menu %q", menu)
		}
	}
}
