package agent

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"gx/internal/model"
	"gx/internal/profile"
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

func TestSilentSummarySurvivesInterruptedRequest(t *testing.T) {
	a, store := newTestAgent(t, "full-access")
	ctx, cancel := context.WithCancelCause(context.Background())
	defer cancel(nil)
	var sends int
	checkSummary := func(history []model.Message) {
		t.Helper()
		last := history[len(history)-1]
		replay := history[len(history)-2]
		if last.Role != "user" || last.Content != model.ToolSummaryPrompt || replay.Role != "assistant" || replay.Content != " \n" || replay.Codex == nil || replay.Codex.Items[0].Encrypted != "opaque" {
			t.Fatal(history)
		}
	}
	a.Provider = turnFunc(func(_ context.Context, history []model.Message, _ []model.Tool, _ func(string)) (model.Message, error) {
		sends++
		reply := model.Message{Role: "assistant"}
		switch sends {
		case 1, 2:
			reply.Calls = []model.Call{toolCall(strconv.Itoa(sends), "list_files", map[string]string{})}
		case 3:
			reply.Content = " \n"
			reply.Codex = &model.CodexReplay{Items: []model.ReasoningItem{{Encrypted: "opaque"}}}
		case 4:
			checkSummary(history)
			cancel(ErrSessionClosing)
			return model.Message{}, ctx.Err()
		default:
			t.Fatal("unexpected request", sends)
		}
		return reply, nil
	})
	if err := a.Run(ctx, "inspect twice"); !errors.Is(err, context.Canceled) || !a.Session.HasPendingTurn() {
		t.Fatal(err)
	}
	id := a.Session.ID()
	if err := a.Session.Close(); err != nil {
		t.Fatal(err)
	}
	var err error
	a.Session, err = session.OpenID(store, a.Workspace.Root, id)
	if err != nil {
		t.Fatal(err)
	}
	a.Provider = turnFunc(func(_ context.Context, history []model.Message, _ []model.Tool, _ func(string)) (model.Message, error) {
		sends++
		if sends != 5 {
			t.Fatal("repeated summary request", sends)
		}
		checkSummary(history)
		return model.Message{Role: "assistant"}, nil
	})
	if err := a.ResumeRequest(context.Background()); err != nil {
		t.Fatal(err)
	}
	detail, err := session.Inspect(store, a.Workspace.Root, id, 0)
	if err != nil || len(detail.History) != 1 || detail.History[0].Assistant == nil || *detail.History[0].Assistant != "Done." || len(a.Session.Operations()) != 2 {
		t.Fatal(detail, err)
	}
}

func TestSummaryRequiresTwoConsecutiveSilentSteps(t *testing.T) {
	for _, tc := range []struct {
		name        string
		commentary  []string
		wantSummary bool
	}{
		{"one step", []string{""}, false},
		{"spoken step resets count", []string{"", "checking", ""}, false},
		{"two silent after prose", []string{"checking", "", ""}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, _ := newTestAgent(t, "full-access")
			sends := 0
			a.Provider = turnFunc(func(_ context.Context, history []model.Message, _ []model.Tool, _ func(string)) (model.Message, error) {
				sends++
				reply := model.Message{Role: "assistant"}
				if sends <= len(tc.commentary) {
					reply.Content = tc.commentary[sends-1]
					reply.Calls = []model.Call{toolCall(strconv.Itoa(sends), "list_files", map[string]string{})}
				} else if sends > len(tc.commentary)+1 {
					if !tc.wantSummary || sends != len(tc.commentary)+2 || history[len(history)-1].Content != model.ToolSummaryPrompt {
						t.Fatalf("unexpected request %d", sends)
					}
					reply.Content = "Summary."
				}
				return reply, nil
			})
			if err := a.Run(context.Background(), "Inspect"); err != nil {
				t.Fatal(err)
			}
			want := "Done."
			if tc.wantSummary {
				want = "Summary."
			}
			h := a.Session.Messages()
			if h[len(h)-1].Content != want {
				t.Fatal(h)
			}
		})
	}
}

func TestRecoverUserStartedChildTurn(t *testing.T) {
	for _, outcome := range []string{"completed", "interrupted"} {
		t.Run(outcome, func(t *testing.T) {
			a, store := newTestAgent(t, "ask")
			child, err := a.Session.OpenChild("reviewer")
			if err != nil {
				t.Fatal(err)
			}
			task := session.ChildTask{Agent: "reviewer", ChildID: child.ID(), WorkID: "gxuser:test", UserStarted: true}
			if err := a.Session.BeginChildPrompt(task); err != nil {
				t.Fatal(err)
			}
			if err := child.BeginTurn(model.Message{Role: "user", Content: "Review this", ChildWorkID: task.WorkID}, "", false); err != nil {
				t.Fatal(err)
			}
			if outcome == "completed" {
				if err := child.AppendReply(model.Message{Role: "assistant", Content: "Done."}); err != nil {
					t.Fatal(err)
				}
			}
			if err := child.Close(); err != nil {
				t.Fatal(err)
			}
			if err := a.Session.Close(); err != nil {
				t.Fatal(err)
			}
			resumed, err := session.Open(store, a.Workspace.Root, true)
			if err != nil {
				t.Fatal(err)
			}
			a.Session = resumed
			for i := 0; i < 2; i++ {
				if _, err := a.recoverChildTasks(); err != nil {
					t.Fatal(err)
				}
				reports := resumed.PendingChildReports()
				if len(resumed.PendingChildTasks()) != 0 {
					t.Fatal("recovered work still pending")
				}
				if outcome == "completed" && len(reports) != 0 {
					t.Fatal(reports)
				}
				if outcome == "interrupted" && (len(reports) != 1 || !strings.Contains(reports[0], `"started_by":"user"`) || !strings.Contains(reports[0], `"outcome":"interrupted"`)) {
					t.Fatal(reports)
				}
			}
		})
	}
}

func TestRecoverQueuedChildSkills(t *testing.T) {
	a, store := newTestAgent(t, "ask")
	a.ChildProvider = func(Provider, profile.AgentProfile) (Provider, string) { return a.Provider, "test" }
	child, err := a.Session.OpenChild("reviewer")
	if err != nil {
		t.Fatal(err)
	}
	names := []string{"review", "summarize", "verify"}
	for _, name := range names {
		task := session.ChildTask{
			Agent: "reviewer", ChildID: child.ID(), WorkID: "gxuser:" + name,
			UserStarted: true, Followup: "$" + name, SkillSpans: []model.SkillSpan{{Name: name}},
		}
		if err := a.Session.BeginChildPrompt(task); err != nil {
			t.Fatal(err)
		}
	}
	if err := errors.Join(child.Close(), a.Session.Close()); err != nil {
		t.Fatal(err)
	}
	a.Session, err = session.Open(store, a.Workspace.Root, true)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Session.Close()
	ctx, cancel := context.WithCancel(context.Background())
	a.children = &askChildren{ctx: ctx, cancel: cancel, named: map[string]*askChild{}, parent: a.Session}
	defer a.closeChildHost(nil)
	resume, err := a.recoverChildTasks()
	if err != nil {
		t.Fatal(err)
	}
	if len(resume) != len(names) || len(a.Session.PendingChildTasks()) != len(names) || len(a.Session.PendingChildReports()) != 0 {
		t.Fatalf("resumed %v, reports %v", resume, a.Session.PendingChildReports())
	}
	for i, name := range names {
		task := resume[i]
		if !task.UserStarted || task.Followup != "$"+name || len(task.SkillSpans) != 1 || task.SkillSpans[0].Name != name {
			t.Fatalf("wrong queued task at %d: %+v", i, task)
		}
	}
}
