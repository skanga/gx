package agent

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gx/internal/model"
	"gx/internal/session"
)

func TestRepeatHoldOnlyForUnresolvedTarget(t *testing.T) {
	a, _ := newTestAgent(t, "full-access")
	ctx := context.Background()
	path := filepath.Join(a.Workspace.Root, "code")
	if err := os.WriteFile(path, []byte("before"), 0644); err != nil {
		t.Fatal(err)
	}
	first := toolCall("lost", "write_file", map[string]string{"path": "code", "content": "after"})
	if err := a.Session.Append(model.Message{Role: "assistant", Calls: []model.Call{first}}); err != nil {
		t.Fatal(err)
	}
	if err := a.Session.StartAt(first, "allowed", path, ""); err != nil {
		t.Fatal(err)
	}
	if err := a.Session.RecoverPending(); err != nil {
		t.Fatal(err)
	}
	other, err := a.Workspace.Prepare(ctx, toolCall("other", "write_file", map[string]string{"path": "sibling", "content": "other"}))
	if err != nil {
		t.Fatal(err)
	}
	if id := a.repeatOf(other); id != "" {
		t.Fatalf("unrelated file held for %q", id)
	}
	retry := toolCall("retry", "edit_file", map[string]string{"path": "code", "old_string": "before", "new_string": "after"})
	action, err := a.Workspace.Prepare(ctx, retry)
	if err != nil {
		t.Fatal(err)
	}
	if id := a.repeatOf(action); id != "lost" {
		t.Fatalf("retry matched %q", id)
	}
	if err = a.Session.StartAt(retry, "approved", path, "lost"); err != nil {
		t.Fatal(err)
	}
	if err = a.Session.Finish(retry.ID, "completed", "edited", action.Edit); err != nil {
		t.Fatal(err)
	}
	if id := a.repeatOf(action); id != "" {
		t.Fatalf("resolved retry still held for %q", id)
	}
}
func TestRepeatShellMatchesCwdAndCommand(t *testing.T) {
	a, _ := newTestAgent(t, "auto")
	ctx := context.Background()
	cmd := toolCall("new", "shell", map[string]string{"command": "pwd"})
	action, err := a.Workspace.Prepare(ctx, cmd)
	if err != nil {
		t.Fatal(err)
	}
	known := session.Operation{Call: toolCall("orig", "shell", map[string]string{"command": "pwd"}), Target: a.Workspace.Root}
	if !repeatedAction(a.Workspace.Root, known, action) {
		t.Fatal("missing repeat")
	}
	known.Target = t.TempDir()
	if repeatedAction(a.Workspace.Root, known, action) {
		t.Fatal("held other cwd")
	}
	known.Target = a.Workspace.Root
	known.Call.Arguments = `{"command":"echo hello"}`
	if repeatedAction(a.Workspace.Root, known, action) {
		t.Fatal("held other command")
	}
}
func TestCancelMultiCallSkipsAllUnstartedCalls(t *testing.T) {
	a, _ := newTestAgent(t, "ask")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	a.Confirm = func(context.Context, ApprovalPrompt) (string, error) { cancel(); return "", ctx.Err() }
	first := toolCall("a", "list_files", map[string]string{})
	second := first
	second.ID = "b"
	a.Provider = turnFunc(func(context.Context, []model.Message, []model.Tool, func(string)) (model.Message, error) {
		return model.Message{Role: "assistant", Calls: []model.Call{first, second}}, nil
	})
	if err := a.Run(ctx, "list files"); err != context.Canceled {
		t.Fatal(err)
	}
	ops := a.Session.Operations()
	if len(ops) != 2 || ops[0].Status != "cancelled" || ops[1].Status != "cancelled" {
		t.Fatal(ops)
	}
}

func TestResumeDeliversSteeringAfterInterruptedTool(t *testing.T) {
	a, root := newTestAgent(t, "full-access")
	s := a.Session
	call := toolCall("pending", "read_file", map[string]string{"path": "README"})
	for _, err := range []error{
		s.BeginTurn(model.Message{Role: "user", Content: "start"}, "instructions", true),
		s.Append(model.Message{Role: "assistant", Calls: []model.Call{call}}),
		s.Start(call, "approved"),
		s.QueueSteering("continue carefully", nil, ""),
		s.Close(),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}
	resumed, err := session.OpenID(root, a.Workspace.Root, s.ID())
	if err != nil {
		t.Fatal(err)
	}
	a.Session = resumed
	a.Provider = turnFunc(func(_ context.Context, history []model.Message, _ []model.Tool, _ func(string)) (model.Message, error) {
		last := history[len(history)-1]
		if last.Role != "user" || !strings.Contains(last.Content, "continue carefully") || history[len(history)-2].ToolCallID != "pending" {
			t.Fatal(history)
		}
		return model.Message{Role: "assistant", Content: "finished"}, nil
	})
	if err := a.ResumeRequest(context.Background()); err != nil {
		t.Fatal(err)
	}
	got, err := session.Inspect(root, a.Workspace.Root, s.ID(), 0)
	if err != nil || got.Total != 1 || len(got.History[0].Execution.Steering) != 1 {
		t.Fatal(got, err)
	}
}
