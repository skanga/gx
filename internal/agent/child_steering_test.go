package agent

import (
	"context"
	"strings"
	"testing"
	"time"

	"gx/internal/model"
	"gx/internal/profile"
)

func TestSteerDelegatedChild(t *testing.T) {
	a, _ := newTestAgent(t, "full-access")
	requested := make(chan struct{})
	received := make(chan model.Message, 1)
	a.ChildProvider = func(Provider, profile.AgentProfile) (Provider, string) {
		first := true
		return turnFunc(func(ctx context.Context, history []model.Message, _ []model.Tool, _ func(string)) (model.Message, error) {
			if first {
				first = false
				close(requested)
				<-ctx.Done()
				return model.Message{}, ctx.Err()
			}
			received <- history[len(history)-1]
			return model.Message{Role: "assistant", Content: "Reviewed."}, nil
		}), "fixture"
	}
	first := true
	a.Provider = turnFunc(func(context.Context, []model.Message, []model.Tool, func(string)) (model.Message, error) {
		if first {
			first = false
			call := model.Call{ID: "delegate", Name: "subagent", Arguments: `{"request":{"action":"message","agent":"reviewer","message":"Review the change."}}`}
			return model.Message{Role: "assistant", Calls: []model.Call{call}}, nil
		}
		return model.Message{Role: "assistant", Content: "Acknowledged."}, nil
	})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	done := make(chan struct{})
	var runErr error
	go func() {
		defer close(done)
		runErr = a.Run(ctx, "Ask the reviewer.")
	}()
	defer func() { cancel(); <-done }()
	select {
	case <-requested:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	case <-done:
		t.Fatal("child did not receive its task", runErr)
	}
	rows := a.Session.AgentRoster()
	if len(rows) != 1 || rows[0].Name != "reviewer" {
		t.Fatal(rows)
	}
	const prompt = "Focus on the tests."
	if err := a.SteerChild(rows[0].ID, prompt); err != nil {
		t.Fatal(err)
	}
	select {
	case <-done:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if runErr != nil {
		t.Fatal(runErr)
	}
	select {
	case m := <-received:
		if m.Role != "user" || !strings.Contains(m.Content, "<user_steering>") || !strings.Contains(m.Content, prompt) {
			t.Fatal(m)
		}
	default:
		t.Fatal("no replacement child request")
	}
	for _, m := range a.Session.Messages() {
		if strings.Contains(m.Content, prompt) {
			t.Fatal("child steering reached the parent")
		}
	}
}
