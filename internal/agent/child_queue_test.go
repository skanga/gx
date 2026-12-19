package agent

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"gx/internal/model"
	"gx/internal/profile"
)

func TestParentMessagesQueueBehindDirectChildTurn(t *testing.T) {
	a, _ := newTestAgent(t, "full-access")
	c, err := a.Session.OpenChild("worker")
	if err != nil {
		t.Fatal(err)
	}
	if err = c.Close(); err != nil {
		t.Fatal(err)
	}
	row := a.Session.AgentRoster()[0]
	ready, release := make(chan struct{}), make(chan struct{})
	draining, retried := make(chan struct{}), make(chan struct{})
	count := 0
	a.ChildProvider = func(Provider, profile.AgentProfile) (Provider, string) {
		return turnFunc(func(ctx context.Context, history []model.Message, _ []model.Tool, _ func(string)) (model.Message, error) {
			last := history[len(history)-1]
			if last.Content == "Direct request." {
				close(ready)
				select {
				case <-release:
				case <-ctx.Done():
					return model.Message{}, ctx.Err()
				}
			} else {
				if count == 0 {
					var parts []string
					for i := 0; i < 64; i++ {
						parts = append(parts, fmt.Sprintf("Message %d", i))
					}
					if last.Content != strings.Join(parts, "\n\n") {
						return model.Message{}, fmt.Errorf("unexpected joined prompt %q", last.Content)
					}
					count = 64
					close(draining)
					select {
					case <-retried:
					case <-ctx.Done():
						return model.Message{}, ctx.Err()
					}
				} else if last.Content == "Message 64" && count == 64 {
					count++
				} else {
					return model.Message{}, fmt.Errorf("unexpected follow-up %q", last.Content)
				}
			}
			return model.Message{Role: "assistant", Content: "Done."}, nil
		}), "fixture"
	}
	a.Provider = turnFunc(func(ctx context.Context, history []model.Message, _ []model.Tool, _ func(string)) (model.Message, error) {
		last := history[len(history)-1]
		if last.Content == "Send messages." {
			reply := model.Message{Role: "assistant"}
			for i := 0; i < 65; i++ {
				id := fmt.Sprintf("send-%d", i)
				rule := "never"
				if i == 64 {
					rule = "every_turn"
				}
				reply.Calls = append(reply.Calls, toolCall(id, "subagent", map[string]string{"action": "message", "agent": "worker", "message": fmt.Sprintf("Message %d", i), "report": rule}))
			}
			return reply, nil
		}
		if last.ToolCallID == "send-64" {
			if !strings.Contains(last.Content, `"error_code":"queue_full"`) {
				return model.Message{}, fmt.Errorf("overflow receipt %q", last.Content)
			}
			if n := len(a.Session.PendingChildTasks()); n != 65 {
				return model.Message{}, fmt.Errorf("saved %d tasks; want 1 running and 64 waiting", n)
			}
			close(release)
			select {
			case <-draining:
			case <-ctx.Done():
				return model.Message{}, ctx.Err()
			}
			call := toolCall("retry", "subagent", map[string]string{"action": "message", "agent": "worker", "message": "Message 64"})
			return model.Message{Role: "assistant", Calls: []model.Call{call}}, nil
		}
		if last.ToolCallID == "retry" {
			if !strings.Contains(last.Content, `"ok":true`) || !strings.Contains(last.Content, `"delivery":"queued"`) {
				return model.Message{}, fmt.Errorf("retry receipt %q", last.Content)
			}
			close(retried)
		}
		return model.Message{Role: "assistant", Content: "Finished."}, nil
	})
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	done := make(chan struct{})
	var runErr error
	go func() {
		defer close(done)
		runErr = a.RunInteractiveChild(ctx, ctx, row, model.Message{Content: "Direct request."}, a.Confirm, func(error) {})
	}()
	defer func() { cancel(); <-done }()
	select {
	case <-ready:
	case <-done:
		t.Fatalf("child exited: %v", runErr)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if _, err := a.Session.QueueForegroundInput("Send messages.", nil, ""); err != nil {
		t.Fatal(err)
	}
	<-done
	if runErr != nil || count != 65 {
		t.Fatalf("delivered %d messages: %v", count, runErr)
	}
	c, err = a.Session.OpenChild("worker")
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if request, _, _ := c.PermissionReviewContext(context.Background(), ""); request != "Direct request." {
		t.Fatalf("queued delegation replaced the last human request: %q", request)
	}
	if direct, typed := c.ChildMessageInput(true); direct || len(typed) > 0 {
		t.Fatalf("parent instructions attributed to user: %v %q", direct, typed)
	}
	if got := c.CurrentChildWork().Reporting(); got != "never" {
		t.Fatalf("refused message changed report rule to %q", got)
	}
}

func TestTerminalInputAfterTurnSettles(t *testing.T) {
	a, _ := newTestAgent(t, "ask")
	a.ChildProvider = func(Provider, profile.AgentProfile) (Provider, string) { t.Fatal("unexpected child"); return nil, "" }
	var prompts []string
	a.Provider = turnFunc(func(_ context.Context, history []model.Message, _ []model.Tool, _ func(string)) (model.Message, error) {
		last := history[len(history)-1]
		if last.Role != "user" {
			t.Fatalf("unexpected last message: %+v", last)
		}
		prompts = append(prompts, last.Content)
		return model.Message{Role: "assistant", Content: "Done."}, nil
	})
	ctx := context.Background()
	if err := a.Run(ctx, "First request."); err != nil {
		t.Fatal(err)
	}
	for _, text := range []string{"Second request.", "Third request."} {
		role, err := a.Session.QueueTerminalInput(text, nil, "")
		if err != nil || role != "user" {
			t.Fatal(role, err)
		}
	}
	if err := a.ResumeRequest(ctx); err != nil {
		t.Fatal(err)
	}
	if strings.Join(prompts, " ") != "First request. Second request. Third request." || a.Session.HasPendingForegroundWork() || a.Session.TurnCount() != 3 {
		t.Fatal(prompts, a.Session.TurnCount())
	}
}
