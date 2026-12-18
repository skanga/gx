package agent

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"gx/internal/model"
	"gx/internal/provider"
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

func retryResponsesClient(wire string) *provider.Client {
	return &provider.Client{Protocol: "codex", Model: "fixture", BaseURL: "http://fixture", APIKey: "synthetic", HTTP: &http.Client{Transport: searchGatewayTransport(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(wire))}, nil
	})}}
}

func TestReassignedResponsesCallSettlesOriginalStart(t *testing.T) {

	history := []model.Message{
		{Role: "assistant", Calls: []model.Call{{ID: "one", Name: "read_file", Arguments: `{"path":"old"}`}}},
		{Role: "tool", ToolCallID: "one", Content: "old contents"},
		{Role: "user", Content: "read another file"},
	}
	const start = `data: {"type":"response.output_item.added","output_index":0,"item":{"type":"function_call","id":"fc","call_id":"one","name":"read_file"}}

data: {"type":"response.function_call_arguments.delta","output_index":0,"delta":"{\"path\":\"new\"}"}

data: {"type":"response.output_item.done","output_index":0,"item":{"type":"function_call","id":"fc","call_id":"one","name":"read_file","arguments":"{\"path\":\"new\"}"}}

`
	const complete = `data: {"type":"response.completed","response":{"status":"completed"}}

`
	const cutoff = `data: {"type":"response.output_item.added","output_index":1,"item":{"type":"function_call","id":"fc2","call_id":"lost","name":"read_file"}}

data: {"type":"response.function_call_arguments.delta","output_index":1,"delta":"{\"path\":\"lost.txt\","}

data: {"type":"response.incomplete","response":{"incomplete_details":{"reason":"max_output_tokens"}}}

`
	for _, tc := range []struct {
		name, end string
		err       error
		notice    string
	}{
		{"recovered", complete, nil, "lost Connection interrupted before lost.txt ran"},
		{"cutoff", cutoff, model.ErrOutputLimit, "lost Cut off at the output limit before lost.txt ran"},
		{"duplicate", strings.Replace(cutoff, `"call_id":"lost"`, `"call_id":"one"`, 1), model.ErrOutputLimit, "gx_call_2 Cut off at the output limit before lost.txt ran"},
		{"missing", strings.Replace(cutoff, `"call_id":"lost",`, "", 1), model.ErrOutputLimit, "gx_call_2 Cut off at the output limit before lost.txt ran"},
		{"reserved", strings.Replace(cutoff, `"call_id":"lost"`, `"call_id":"gx_call_1"`, 1), model.ErrOutputLimit, "gx_call_2 Cut off at the output limit before lost.txt ran"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, _ := newTestAgent(t, "full-access")
			wire := start + tc.end
			client := retryResponsesClient(wire)
			var notices []string
			a.UnexecutedTool = func(id, name, reason string) { notices = append(notices, id+" "+reason) }
			msg, err := a.requestWithRetry(context.Background(), false, nil, func(ctx context.Context, _ requestAttempt) (model.Message, error) {
				if tc.end == complete {
					model.ProvisionalToolFrom(ctx)("lost", "read_file", "lost.txt")
				}
				return client.Turn(ctx, history, nil, nil)
			})
			if !errors.Is(err, tc.err) || len(msg.Calls) != 1 || msg.Calls[0].ID != "gx_call_1" {
				t.Fatal(err, msg.Calls)
			}
			if !reflect.DeepEqual(notices, []string{tc.notice}) {
				t.Fatal(notices)
			}
		})
	}
}

func TestCutoffKeepsUnfinishedReadBeforeAcceptedDuplicate(t *testing.T) {
	a, _ := newTestAgent(t, "full-access")
	const wire = `data: {"type":"response.output_item.added","output_index":0,"item":{"type":"function_call","call_id":"dup","name":"read_file","arguments":"{\"path\":\"partial.txt\","}}

data: {"type":"response.output_item.added","output_index":1,"item":{"type":"function_call","call_id":"dup","name":"read_file","arguments":"{\"path\":\"ready.txt\"}"}}

data: {"type":"response.output_item.added","output_index":2,"item":{"type":"function_call","call_id":"last","name":"read_file","arguments":"{\"path\":\"last.txt\","}}

data: {"type":"response.incomplete","response":{"incomplete_details":{"reason":"max_output_tokens"}}}

`
	client := retryResponsesClient(wire)
	var notices []string
	a.UnexecutedTool = func(id, name, reason string) { notices = append(notices, reason) }
	msg, err := a.requestWithRetry(context.Background(), false, nil, func(ctx context.Context, _ requestAttempt) (model.Message, error) {
		return client.Turn(ctx, []model.Message{{Role: "user", Content: "read files"}}, nil, nil)
	})
	if !errors.Is(err, model.ErrOutputLimit) || len(msg.Calls) != 1 || msg.Calls[0].Arguments != `{"path":"ready.txt"}` {
		t.Fatal(err, msg.Calls)
	}
	if !reflect.DeepEqual(notices, []string{"Cut off at the output limit before last.txt ran", "Cut off at the output limit before partial.txt ran"}) {
		t.Fatal(notices)
	}
}

func TestRefusedLoginRetryRequiresInteractiveHost(t *testing.T) {
	for _, interactive := range []bool{false, true} {
		a, _ := newTestAgent(t, "auto")
		var output strings.Builder
		a.Print = func(text string) { output.WriteString(text) }
		if interactive {
			a.ContinueAfterFailure = func(context.Context, string, session.RequestRetry) error {
				t.Fatal("unexpected sign-in picker")
				return nil
			}
		} else {
			a.ContinueAfterFailure = nil
		}
		calls := 0
		denied := errors.New("HTTP 401")
		a.Provider = turnFunc(func(context.Context, []model.Message, []model.Tool, func(string)) (model.Message, error) {
			calls++
			if calls <= 2 {
				return model.Message{}, &model.RetryFailure{Cause: "login_refused", Notice: "team recovery guidance", Label: "Gateway refused the login", After: time.Millisecond, Err: denied}
			}
			return model.Message{Role: "assistant", Content: "done"}, nil
		})
		err := a.Run(context.Background(), "hi")
		notices := strings.Count(output.String(), "team recovery guidance")
		if interactive {
			if err != nil || calls != 3 || notices != 1 {
				t.Fatal(err, calls, output.String())
			}
		} else if !errors.Is(err, denied) || calls != 1 || notices != 0 {
			t.Fatal(err, calls, output.String())
		}
	}
}
