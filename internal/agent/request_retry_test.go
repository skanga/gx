package agent

import (
	"bytes"
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"gx/internal/model"
	"gx/internal/session"
)

type namedRetryProvider struct{ turnFunc }

func (namedRetryProvider) CallIdentity() (string, string) { return "local", "fixture" }

func TestRetryReplaysToolResultAndResumesAfterHangup(t *testing.T) {
	a, root := newTestAgent(t, "full-access")
	ctx, cancel := context.WithCancelCause(context.Background())
	defer cancel(nil)
	a.RetryStatus = func(st model.RetryStatus) {
		if st.State == "waiting" {
			cancel(ErrSessionClosing)
		}
	}
	attempt := 0
	var original []model.Message
	a.Provider = namedRetryProvider{turnFunc(func(_ context.Context, h []model.Message, _ []model.Tool, _ func(string)) (model.Message, error) {
		attempt++
		if attempt == 1 {
			return model.Message{Role: "assistant", Calls: []model.Call{toolCall("once", "list_files", map[string]string{})}}, nil
		}
		original = h
		return model.Message{}, &model.RetryFailure{Cause: "server", Label: "Gateway error", Err: errors.New("HTTP 503")}
	})}
	err := a.Run(ctx, "list this directory")
	if !errors.Is(err, context.Canceled) || !a.Session.HasPendingTurn() || a.Session.RequestRetry().Attempt != 1 {
		t.Fatal(err, a.Session.RequestRetry())
	}
	id := a.Session.ID()
	if err := a.Session.Close(); err != nil {
		t.Fatal(err)
	}
	a.Session, err = session.OpenID(root, a.Workspace.Root, id)
	if err != nil {
		t.Fatal(err)
	}
	var statuses []model.RetryStatus
	a.RetryStatus = func(st model.RetryStatus) {
		if st.State != "" {
			statuses = append(statuses, st)
		}
	}
	a.Provider = namedRetryProvider{turnFunc(func(_ context.Context, h []model.Message, _ []model.Tool, _ func(string)) (model.Message, error) {
		if !reflect.DeepEqual(original, h) {
			t.Fatal("resent history changed")
		}
		return model.Message{Role: "assistant", Content: "done"}, nil
	})}
	if err := a.ResumeRequest(context.Background()); err != nil {
		t.Fatal(err)
	}
	calls := a.Session.Messages()[0].ModelCalls
	if len(calls) != 3 || calls[0].Finish != "tool_calls" || calls[1].Failure != "server" || calls[1].NextTry != 0 || calls[2].RecoveredOn != 2 || calls[2].ResentAs != 0 || calls[2].AfterSteps != 1 {
		t.Fatalf("unexpected resumed model calls: %+v", calls)
	}
	if len(a.Session.Operations()) != 1 || a.Session.RequestRetry().Attempt != 0 || len(statuses) != 2 || statuses[0].State != "retrying" || statuses[1].State != "recovered" || statuses[1].Attempt != 2 {
		t.Fatal(a.Session.Operations(), statuses)
	}
}

func TestRetryServerStreakAndBudget(t *testing.T) {
	a, _ := newTestAgent(t, "auto")
	n := 0
	a.Provider = turnFunc(func(ctx context.Context, _ []model.Message, _ []model.Tool, _ func(string)) (model.Message, error) {
		n++
		if model.FastDisabled(ctx) != (n == 4) {
			t.Fatalf("wrong fast setting on attempt %d", n)
		}
		if n < 4 {
			return model.Message{}, &model.RetryFailure{Cause: "server", Label: "Gateway error", Fast: true, After: time.Millisecond, Err: errors.New("HTTP 503")}
		}
		return model.Message{Role: "assistant", Content: "done"}, nil
	})
	if err := a.Run(context.Background(), "hi"); err != nil || n != 4 {
		t.Fatal(err, n)
	}
	a.RetryBudget = 5 * time.Minute
	n = 0
	a.Provider = turnFunc(func(context.Context, []model.Message, []model.Tool, func(string)) (model.Message, error) {
		n++
		return model.Message{}, &model.RetryFailure{Cause: "rate_limited", Label: "Rate limited", After: 6 * time.Minute, Err: errors.New("HTTP 429")}
	})
	err := a.Run(context.Background(), "again")
	if err == nil || !strings.Contains(err.Error(), "429") || n != 1 {
		t.Fatal(err, n)
	}
}

// The replacement can be a tool call with no text delta of its own.
func TestToolOnlyReplacementPreservesEarlierCommentary(t *testing.T) {
	a, _ := newTestAgent(t, "full-access")
	var output bytes.Buffer
	a.AssistantText = func(text string) { output.WriteString(text) }
	a.RestartAnswer = func(n int) { output.Truncate(output.Len() - n) }
	var attempt int
	a.Provider = turnFunc(func(_ context.Context, history []model.Message, _ []model.Tool, emit func(string)) (model.Message, error) {
		attempt++
		switch attempt {
		case 1:
			emit("Inspecting. ")
			return model.Message{Role: "assistant", Content: "Inspecting. ", Calls: []model.Call{toolCall("one", "list_files", map[string]string{})}}, nil
		case 2:
			emit("obsolete café")
			return model.Message{}, &model.RetryFailure{Cause: "dropped", Label: "Connection lost", After: time.Millisecond, Err: errors.New("incomplete")}
		case 3:
			return model.Message{Role: "assistant", Calls: []model.Call{toolCall("two", "list_files", map[string]string{})}}, nil
		}
		for _, m := range history {
			if strings.Contains(m.Content, "obsolete") || m.InterruptedReply != "" {
				t.Fatal(m)
			}
		}
		emit("Done.")
		return model.Message{Role: "assistant", Content: "Done."}, nil
	})
	if err := a.Run(context.Background(), "Inspect twice"); err != nil || attempt != 4 || output.String() != "Inspecting. Done." || len(a.Session.Operations()) != 2 {
		t.Fatal(err, attempt, output.String(), a.Session.Operations())
	}
}

func TestContentFilterStopsWithoutInteractiveHost(t *testing.T) {
	a, _ := newTestAgent(t, "auto")
	attempts := 0
	a.Provider = turnFunc(func(context.Context, []model.Message, []model.Tool, func(string)) (model.Message, error) {
		attempts++
		return model.Message{}, &model.RetryFailure{Cause: "content_filter", Label: "Blocked by the content filter", Err: errors.New("blocked")}
	})
	if err := a.Run(context.Background(), "hello"); err == nil || attempts != 4 {
		t.Fatal(attempts, err)
	}
}

func TestResumeWaitsForContentFilterChoice(t *testing.T) {
	a, root := newTestAgent(t, "auto")
	ctx, cancel := context.WithCancelCause(context.Background())
	defer cancel(nil)
	attempts := 0
	a.Provider = turnFunc(func(context.Context, []model.Message, []model.Tool, func(string)) (model.Message, error) {
		attempts++
		return model.Message{}, &model.RetryFailure{Cause: "content_filter", Label: "Blocked by the content filter", Err: errors.New("blocked")}
	})
	a.ContinueAfterFailure = func(ctx context.Context, _ string, _ session.RequestRetry) error {
		cancel(ErrSessionClosing)
		return ctx.Err()
	}
	if err := a.Run(ctx, "hello"); !errors.Is(err, context.Canceled) || attempts != 4 || !a.Session.RequestRetry().AwaitFilterChoice {
		t.Fatal(attempts, err, a.Session.RequestRetry())
	}
	id := a.Session.ID()
	if err := a.Session.Close(); err != nil {
		t.Fatal(err)
	}
	var err error
	a.Session, err = session.OpenID(root, a.Workspace.Root, id)
	if err != nil {
		t.Fatal(err)
	}
	continued := false
	a.ContinueAfterFailure = func(context.Context, string, session.RequestRetry) error { continued = true; return nil }
	a.Provider = turnFunc(func(context.Context, []model.Message, []model.Tool, func(string)) (model.Message, error) {
		if !continued {
			t.Fatal("sent before user continued")
		}
		return model.Message{Role: "assistant", Content: "done"}, nil
	})
	if err := a.ResumeRequest(context.Background()); err != nil || !continued {
		t.Fatal(continued, err)
	}
}

func TestEditorRecoveryAttemptsAndCountdown(t *testing.T) {
	a, _ := newTestAgent(t, "ask")
	a.HookSurface = "acp"
	if err := a.Session.BeginTurn(model.Message{Role: "user", Content: "check"}, "system", false); err != nil {
		t.Fatal(err)
	}
	if err := a.Session.SaveRequestRetry(session.RequestRetry{Attempt: 1, Cause: "offline", Offline: 1}, false); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var got []model.RetryStatus
	a.RetryStatus = func(status model.RetryStatus) {
		if status.State != "" {
			got = append(got, status)
		}
		if len(got) == 3 {
			cancel()
		}
	}
	_, err := a.requestWithRetry(ctx, false, nil, func(_ context.Context, attempt requestAttempt) (model.Message, error) {
		if attempt.number != 2 {
			t.Fatalf("unexpected request number %d", attempt.number)
		}
		return model.Message{}, &model.RetryFailure{Cause: "offline", Label: "Offline", Err: errors.New("offline")}
	})
	want := []model.RetryStatus{
		{State: "retrying", Attempt: 1, Message: "Resuming the interrupted request · attempt 2"},
		{State: "waiting", Attempt: 1, Cause: "offline", Message: "Offline · next try in 2s"},
		{State: "waiting", Attempt: 1, Cause: "offline", Message: "Offline · next try in 1s"},
	}
	if !errors.Is(err, context.Canceled) || !reflect.DeepEqual(got, want) || a.Session.RequestRetry().Attempt != 2 {
		t.Fatal(err, got, a.Session.RequestRetry())
	}
}
