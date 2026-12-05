package agent

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"unicode/utf8"

	"gx/internal/model"
	"gx/internal/session"
)

func TestCompactCancelRetryAndFork(t *testing.T) {
	a, root := newTestAgent(t, "ask")
	for _, p := range []string{"first", "second", "third"} {
		for _, m := range []model.Message{{Role: "user", Content: p}, {Role: "assistant", Content: "finished " + p}} {
			if err := a.Session.Append(m); err != nil {
				t.Fatal(err)
			}
		}
	}
	original := a.Session.Messages()
	originalContext := a.Session.ContextMessages()
	ctx, cancel := context.WithCancel(context.Background())
	a.Provider = turnFunc(func(context.Context, []model.Message, []model.Tool, func(string)) (model.Message, error) {
		cancel()
		return model.Message{Role: "assistant", Content: "partial summary"}, nil
	})
	if _, err := a.Compact(ctx, ""); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancel: %v", err)
	}
	if !reflect.DeepEqual(originalContext, a.Session.ContextMessages()) {
		t.Fatal("interrupted compaction changed context")
	}
	a.Provider = turnFunc(func(context.Context, []model.Message, []model.Tool, func(string)) (model.Message, error) {
		return model.Message{Role: "assistant", Content: "saved notes"}, nil
	})
	for i := 0; i < 2; i++ {
		if _, err := a.Compact(context.Background(), ""); err != nil {
			t.Fatal(err)
		}
	}
	if !reflect.DeepEqual(original, a.Session.Messages()) {
		t.Fatal("compaction changed transcript")
	}
	for index := 0; index < 3; index++ {
		fork, _, err := a.Session.ForkBefore(root, index)
		if err != nil {
			t.Fatal(err)
		}
		history := fork.ContextMessages()
		if err := fork.Close(); err != nil {
			t.Fatal(err)
		}
		if len(history) != min(index, 1) {
			t.Fatalf("fork %d: %v", index, history)
		}
		if index > 0 && (!strings.Contains(history[0].Content, "saved notes") || !strings.Contains(history[0].Content, original[2*(index-1)].Content)) {
			t.Fatalf("wrong fork context: %v", history)
		}
		if index == 2 && (!strings.Contains(history[0].Content, "L1") || strings.Contains(history[0].Content, "finished first")) {
			t.Fatalf("older checkpoint was not folded: %v", history)
		}
	}
}

func TestSummaryOverflowRetriesSmallerExcerpts(t *testing.T) {
	a, _ := newTestAgent(t, "ask")
	for _, p := range []string{strings.Repeat("測試 ", 1000), "next"} {
		if err := a.Session.Append(model.Message{Role: "user", Content: p}); err != nil {
			t.Fatal(err)
		}
	}
	originalContext := a.Session.ContextMessages()
	attempts, previous := 0, 0
	a.Provider = turnFunc(func(_ context.Context, m []model.Message, _ []model.Tool, _ func(string)) (model.Message, error) {
		attempts++
		size := 0
		for _, msg := range m {
			size += len(msg.Content)
			if !utf8.ValidString(msg.Content) {
				t.Fatal("split character")
			}
		}
		if attempts > 1 && size >= previous {
			t.Fatalf("attempt %d grew to %d from %d", attempts, size, previous)
		}
		previous = size
		return model.Message{}, model.ErrContextOverflow
	})
	if _, err := a.Compact(context.Background(), ""); !errors.Is(err, model.ErrContextOverflow) || attempts != 4 {
		t.Fatalf("attempts = %d, error = %v", attempts, err)
	}
	if !reflect.DeepEqual(originalContext, a.Session.ContextMessages()) {
		t.Fatal("failed compaction changed context")
	}
}

func TestResumeRefoldsReasoningFromBeforeCheckpoint(t *testing.T) {
	a, root := newTestAgent(t, "ask")
	prior := &model.CodexReplay{Model: "gpt-6-astra", Items: []model.ReasoningItem{{Encrypted: "original"}}}
	for _, m := range []model.Message{{Role: "user", Content: "old"}, {Role: "assistant", Content: "done"}, {Role: "user", Content: "retained"}, {Role: "assistant", Content: "saved answer", Codex: prior}} {
		if err := a.Session.Append(m); err != nil {
			t.Fatal(err)
		}
	}
	// Reproduce a checkpoint made by an older gx that retained the second turn.
	if err := a.Session.SaveCheckpoint(0, 2, "first summary", session.CompactionFollowUp{}, ""); err != nil {
		t.Fatal(err)
	}
	reopen := func() {
		t.Helper()
		id := a.Session.ID()
		if err := a.Session.Close(); err != nil {
			t.Fatal(err)
		}
		var err error
		a.Session, err = session.OpenID(root, a.Workspace.Root, id)
		if err != nil {
			t.Fatal(err)
		}
	}
	reopen()
	// The failed summary must leave the checkpoint and its archive intact.
	failures := 0
	a.Provider = turnFunc(func(_ context.Context, _ []model.Message, tools []model.Tool, _ func(string)) (model.Message, error) {
		if len(tools) > 0 {
			t.Fatal("sent the conversation before repairing its checkpoint")
		}
		failures++
		return model.Message{}, model.ErrContextOverflow
	})
	if err := a.Run(context.Background(), "retry this later"); !errors.Is(err, model.ErrContextOverflow) || failures != 4 || !a.Session.NeedsReasoningRefold() {
		t.Fatalf("failed summary: attempts=%d err=%v", failures, err)
	}
	calls := 0
	a.Provider = turnFunc(func(_ context.Context, h []model.Message, tools []model.Tool, _ func(string)) (model.Message, error) {
		calls++
		for _, m := range h {
			if m.Codex != nil {
				t.Fatal("replayed bound reasoning across a summary")
			}
		}
		if len(tools) == 0 {
			return model.Message{Role: "assistant", Content: "updated work notes"}, nil
		}
		if h[len(h)-1].Content != "continue" {
			t.Fatal("lost current user prompt", h)
		}
		return model.Message{Role: "assistant", Content: "new answer", Codex: prior}, nil
	})
	if err := a.Run(context.Background(), "continue"); err != nil {
		t.Fatal(err)
	}
	if calls < 2 {
		t.Fatal("sent conversation without first folding retained reasoning")
	}
	reopen()
	if a.Session.NeedsReasoningRefold() {
		t.Fatal("new reasoning should survive resume")
	}
	found := false
	for _, m := range a.Session.ContextMessages() {
		if m.Codex != nil {
			if m.Content != "new answer" || m.Codex.Items[0].Encrypted != "original" {
				t.Fatal(m)
			}
			found = true
		}
	}
	if !found || a.Session.Messages()[3].Codex == nil {
		t.Fatal("lost new replay or archived replay")
	}
}

type bindingProvider struct{ turnFunc }

func (bindingProvider) BindsReasoning() bool { return true }

func TestManualCompactionFoldsBoundTurns(t *testing.T) {
	for _, tc := range []struct {
		name        string
		callerBinds bool
		replay      string
		remaining   int
	}{
		{"active model binds", true, "", 0},
		{"retained model binds", false, "gpt-6", 0},
		{"retained model allows replay", false, "gpt-5", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, _ := newTestAgent(t, "ask")
			assistant := model.Message{Role: "assistant", Content: "second answer"}
			if tc.replay != "" {
				assistant.Codex = &model.CodexReplay{Model: tc.replay, Items: []model.ReasoningItem{{Encrypted: "opaque"}}}
			}
			for _, m := range []model.Message{{Role: "user", Content: "first"}, {Role: "assistant", Content: "first answer"}, {Role: "user", Content: "second"}, assistant} {
				if err := a.Session.Append(m); err != nil {
					t.Fatal(err)
				}
			}
			fn := turnFunc(func(_ context.Context, h []model.Message, _ []model.Tool, _ func(string)) (model.Message, error) {
				for _, m := range h {
					if m.Codex != nil {
						t.Fatal("opaque replay in summary request")
					}
				}
				return model.Message{Role: "assistant", Content: "summary"}, nil
			})
			a.Provider = fn
			if tc.callerBinds {
				a.Provider = bindingProvider{fn}
			}
			if _, err := a.Compact(context.Background(), ""); err != nil {
				t.Fatal(err)
			}
			users := 0
			for _, m := range a.Session.ContextMessages() {
				if m.Role == "user" {
					users++
				}
			}
			if users != tc.remaining {
				t.Fatalf("kept %d raw turns, want %d", users, tc.remaining)
			}
		})
	}
}

func TestCancelCompactionDuringFollowUp(t *testing.T) {
	a, _ := newTestAgent(t, "ask")
	call := toolCall("read", "read_file", map[string]string{"path": "README.md"})
	for _, m := range []model.Message{{Role: "user", Content: "inspect"}, {Role: "assistant", Calls: []model.Call{call}}, {Role: "tool", ToolCallID: call.ID, Content: "file"}, {Role: "assistant", Content: "done"}, {Role: "user", Content: "continue"}} {
		if err := a.Session.Append(m); err != nil {
			t.Fatal(err)
		}
	}
	original := a.Session.ContextMessages()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	calls := 0
	a.Provider = turnFunc(func(context.Context, []model.Message, []model.Tool, func(string)) (model.Message, error) {
		calls++
		if calls == 2 {
			cancel()
			return model.Message{}, context.Canceled
		}
		return model.Message{Role: "assistant", Content: "Initial summary."}, nil
	})
	if _, err := a.Compact(ctx, ""); !errors.Is(err, context.Canceled) || calls != 2 {
		t.Fatalf("calls=%d err=%v", calls, err)
	}
	if !reflect.DeepEqual(original, a.Session.ContextMessages()) {
		t.Fatal("cancelled follow-up saved a checkpoint")
	}
}
