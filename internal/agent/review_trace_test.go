package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gx/internal/model"
	"gx/internal/permissions"
	"gx/internal/provider"
)

func TestReviewTraceRetention(t *testing.T) {
	a := new(Agent)
	child := &Agent{parentAgent: a}
	now := time.Now()
	trace := ReviewTrace{At: now, Origin: "subagent"}
	for i := 0; i < 19; i++ {
		trace.sent(time.Millisecond, context.DeadlineExceeded)
	}
	trace.sent(time.Millisecond, nil)
	child.reviewHistoryStore().finish(trace, false, nil)
	for i := 0; i < 35; i++ {
		child.recordReusedReview(context.Background(), model.Call{ID: "cached", Name: "shell"}, permissions.HeldReview{Result: `{"error":{"reason":"review_caution"}}`})
	}
	for i := 0; i < 64; i++ {
		a.reviewHistoryStore().finish(ReviewTrace{At: now}, true, nil)
	}
	counts, recent, held := a.ReviewTraces()
	if counts.Reviews != 65 || counts.Reused != 35 || counts.Outcomes["clear"] != 64 || counts.Outcomes["caution"] != 1 || len(recent) != 64 || len(held) != 32 {
		t.Fatal(counts, len(recent), len(held))
	}
	if len(trace.Attempts) != 16 || trace.AttemptsOmitted != 4 || trace.Attempts[14].Result != "timed_out" || trace.Attempts[15].Result != "answered" {
		t.Fatal(trace)
	}
	if held[0].Origin != "subagent" || !held[0].Reused || held[0].ElapsedMS != nil || recent[0].Outcome != "clear" {
		t.Fatal(held[0], recent[0])
	}
}

func TestReviewTracePayload(t *testing.T) {
	for _, tt := range []struct{ input, want string }{
		{`{"api_key":"secret value","command":"ls"}`, `{"api_key":"[redacted]","command":"ls"}`},
		{"task-list", "task-list"},
		{"Inspect this.\nTOKEN=sample-value", "Inspect this.\nTOKEN=[redacted]"},
		{"GITHUB_TOKEN='two words' git status", "GITHUB_TOKEN='[redacted]' git status"},
		{"echo ghp_abcdef1234567890", "echo [redacted]"},
		{"https://user:password@example.org", "https://[redacted]@example.org"},
		{"Bearer first-part\nsecond-part", "[redacted]"},
		{`{"arguments":"{\"token\":\"secret value\"}"}`, "[redacted]"},
	} {
		preview, n, omitted := model.ReviewTracePayload(tt.input, 240)
		if preview != tt.want || n != len(tt.input) || omitted != 0 {
			t.Errorf("%q => %q, %d, %d", tt.input, preview, n, omitted)
		}
	}
	value := strings.Repeat("x", 239) + "界"
	preview, total, omitted := model.ReviewTracePayload(value, 240)
	if preview != value[:239] || total != 242 || omitted != 3 {
		t.Fatal(preview, total, omitted)
	}
}

func TestTurnReviewBudgetTrace(t *testing.T) {
	a, _ := newTestAgent(t, "auto")
	a.HookSurface = "ask"
	path := filepath.Join(t.TempDir(), "outside")
	if err := os.WriteFile(path, []byte("before"), 0600); err != nil {
		t.Fatal(err)
	}
	var calls []model.Call
	for i := 0; i < 65; i++ {
		calls = append(calls, toolCall(fmt.Sprintf("call-%d", i), "write_file", map[string]string{"path": path, "content": "after"}))
	}
	sends := 0
	a.Provider = turnFunc(func(_ context.Context, _ []model.Message, tools []model.Tool, _ func(string)) (model.Message, error) {
		if len(tools) == 0 {
			sends++
			return model.Message{}, errors.New("review failed")
		}
		reply := model.Message{Role: "assistant", Calls: calls}
		calls = nil
		if len(reply.Calls) == 0 {
			reply.Content = "done"
		}
		return reply, nil
	})
	if err := a.Run(context.Background(), "update the external file"); err != nil {
		t.Fatal(err)
	}
	counts, rows, held := a.ReviewTraces()
	if sends != 64 || counts.Reviews != 65 || len(rows) != 64 || len(held) != 32 {
		t.Fatal(sends, counts, len(rows), len(held))
	}
	last := rows[len(rows)-1]
	quotedPath, err := json.Marshal(path)
	if err != nil {
		t.Fatal(err)
	}
	if last.Reason != "turn_review_budget_exhausted" || last.CallID != "call-64" || last.Origin != "root" || last.Outcome != "unavailable" || len(last.Attempts) != 0 || last.ElapsedMS == nil || *last.ElapsedMS != 0 || last.ActionKind != "" || !strings.Contains(last.Action, string(quotedPath)) || held[len(held)-1].CallID != last.CallID {
		t.Fatal(last)
	}
	if b, err := os.ReadFile(path); err != nil || string(b) != "before" {
		t.Fatal(string(b), err)
	}
	calls = []model.Call{toolCall("next", "write_file", map[string]string{"path": path, "content": "after"})}
	if err := a.Run(context.Background(), "try again"); err != nil || sends != 65 {
		t.Fatal(err, sends)
	}
}

func TestUnconfiguredDelegatedReviewTrace(t *testing.T) {
	a, _ := newTestAgent(t, "auto")
	turn := permissions.Turn{ReviewSkipped: a.recordSkippedReview}
	ctx := context.WithValue(context.Background(), delegatedReviewKey{}, reviewOrigin{})
	call := model.Call{ID: "child-call", Name: "shell", Arguments: `{"command":"touch marker.txt"}`}
	action, err := a.Workspace.Prepare(ctx, call)
	if err != nil {
		t.Fatal(err)
	}
	prompted := false
	a.Confirm = func(_ context.Context, prompt ApprovalPrompt) (string, error) {
		if prompt.Explanation != "Safety review unavailable: no reviewer is set up. Allow or reject this action yourself." {
			t.Fatal(prompt.Explanation)
		}
		_, rows, _ := a.ReviewTraces()
		if len(rows) != 1 || rows[0].Origin != "subagent" || rows[0].Reason != "reviewer_unconfigured" || rows[0].Action != call.Arguments || len(rows[0].Attempts) != 0 {
			t.Fatal(rows)
		}
		prompted = true
		return "yes", nil
	}
	allow, _, err := a.authorize(ctx, "auto", "", "", "", action, &turn, false)
	if !allow || !prompted || err != nil {
		t.Fatal(allow, prompted, err)
	}
}

func TestInvalidReviewContextTrace(t *testing.T) {
	a, _ := newTestAgent(t, "auto")
	a.HookSurface = "ask"
	a.Provider = &provider.Client{Protocol: "chat", Model: "test"}
	call := model.Call{Name: "shell", Arguments: `{"command":"touch marker.txt"}`}
	action, err := a.Workspace.Prepare(context.Background(), call)
	if err != nil {
		t.Fatal(err)
	}
	allowed, result, err := a.authorize(context.Background(), "auto", "", "", "", action, new(permissions.Turn), false)
	_, rows, _ := a.ReviewTraces()
	if err != nil || allowed || !strings.Contains(result, `"review_cause":"invalid_context"`) || len(rows) != 1 || rows[0].Reason != "invalid_context" || len(rows[0].Attempts) != 0 {
		t.Fatal(allowed, result, err, rows)
	}
}
