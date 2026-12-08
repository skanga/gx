package agent

import (
	"context"
	"strings"
	"testing"

	"gx/internal/model"
	"gx/internal/session"
)

func TestReopenArchiveAfterCompaction(t *testing.T) {
	a, _ := newTestAgent(t, "full-access")
	original := toolCall("original", "grep_files", map[string]string{"pattern": "retry", "path": "src"})
	for _, m := range []model.Message{{Role: "user", Content: "find retry"}, {Role: "assistant", Calls: []model.Call{original}}} {
		if err := a.Session.Append(m); err != nil {
			t.Fatal(err)
		}
	}
	if err := a.Session.Start(original, "approved"); err != nil {
		t.Fatal(err)
	}
	if err := a.Session.Finish(original.ID, "completed", "1: retry", nil); err != nil {
		t.Fatal(err)
	}
	if err := a.Session.Append(model.Message{Role: "assistant", Content: "Found it."}); err != nil {
		t.Fatal(err)
	}
	if err := a.Session.SaveCheckpoint(0, len(a.Session.Messages()), "Found retry in src.", session.CompactionFollowUp{}, ""); err != nil {
		t.Fatal(err)
	}
	call := model.Call{ID: "reopen", Name: "read_tool_result", Arguments: `{"request":{"handle":"t1","query":"1: retry"}}`}
	a.Provider = scripted(t, []model.Call{call}, func(h []model.Message) (model.Message, error) {
		m := h[len(h)-1]
		if m.ToolCallID != "reopen" || !strings.Contains(m.Content, "1: retry") || strings.Contains(m.Content, "Arguments:") {
			t.Fatalf("provider page %q", m.Content)
		}
		return model.Message{Role: "assistant", Content: "done"}, nil
	})
	if err := a.Run(context.Background(), "Search the earlier record."); err != nil {
		t.Fatal(err)
	}
	if got := a.Session.OpenedToolRecord(call.ID); got == nil || got.Kind != "search" || got.Target != "retry" {
		t.Fatalf("saved record %+v", got)
	}
}
