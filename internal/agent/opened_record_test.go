package agent

import (
	"context"
	"strings"
	"testing"

	"gx/internal/model"
	"gx/internal/permissions"
	"gx/internal/session"
)

func TestReopenArchiveAfterCompaction(t *testing.T) {
	a, _ := newTestAgent(t, "ask")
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
	blocked := model.Call{ID: "blocked", Name: "read_tool_result", Arguments: `{"request":{"handle":"t1"}}`}
	action, err := a.Workspace.Prepare(context.Background(), blocked)
	if err != nil {
		t.Fatal(err)
	}
	key, _ := permissions.ExactActionKey(action)
	change, err := a.Session.PrepareRule(key, "read_tool_result", "deny")
	if err != nil {
		t.Fatal(err)
	}
	if err := change.Apply(); err != nil {
		t.Fatal(err)
	}
	a.Provider = scripted(t, []model.Call{blocked, call}, func(h []model.Message) (model.Message, error) {
		denied := h[len(h)-2]
		if denied.ToolCallID != blocked.ID || !strings.Contains(denied.Content, "policy_denied") || strings.Contains(denied.Content, "1: retry") {
			t.Fatalf("denied page %q", denied.Content)
		}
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
