package agent

import (
	"context"
	"strings"
	"testing"

	"gx/internal/model"
	"gx/internal/profile"
)

func TestSubagentMessageBoundaries(t *testing.T) {
	exact := strings.Repeat("é", 32768)
	for _, tc := range []struct{ name, action, target, message, want string }{
		{"limit", "message", "parent", exact, "no_parent"},
		{"above", "message", "new-child", exact + "x", "invalid_message"},
		{"parent above", "message", "parent", exact + "x", "invalid_message"},
		{"nul", "message", "new-child", "a\x00b", "invalid_message"},
		{"whitespace", "message", "parent", " ", "no_parent"},
		{"deny empty", "deny", "new-child", "", "child_unavailable"},
		{"deny above", "deny", "new-child", exact + "x", "invalid_message"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, _ := newTestAgent(t, "full-access")
			a.ChildProvider = func(Provider, profile.AgentProfile) (Provider, string) {
				t.Error("unexpected child creation")
				return nil, ""
			}
			var receipt string
			a.Provider = turnFunc(func(_ context.Context, history []model.Message, _ []model.Tool, _ func(string)) (model.Message, error) {
				last := history[len(history)-1]
				if last.Role == "user" {
					call := toolCall("test", "subagent", map[string]string{"action": tc.action, "agent": tc.target, "message": tc.message})
					return model.Message{Role: "assistant", Calls: []model.Call{call}}, nil
				}
				receipt = last.Content
				return model.Message{Role: "assistant", Content: "Done."}, nil
			})
			if err := a.Run(context.Background(), "Check the limit."); err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(receipt, `"error_code":"`+tc.want+`"`) || a.Session.HasChild("new-child") {
				t.Fatalf("unexpected receipt: %.500s", receipt)
			}
		})
	}
}

func TestChildMessageAtLimitDeliveredBothWays(t *testing.T) {
	a, _ := newTestAgent(t, "full-access")
	a.Workspace.MaxToolResultBytes = 1024
	payload := strings.Repeat("é", 32768)
	send := func(name string) model.Message {
		call := toolCall("to-"+name, "subagent", map[string]string{"action": "message", "agent": name, "message": payload})
		return model.Message{Role: "assistant", Calls: []model.Call{call}}
	}
	var delivered bool
	a.Provider = turnFunc(func(_ context.Context, history []model.Message, _ []model.Tool, _ func(string)) (model.Message, error) {
		last := history[len(history)-1]
		if last.Content == "Start." {
			return send("reviewer"), nil
		}
		for _, m := range history {
			if len(m.Calls) == 0 && strings.Contains(m.Content, payload) {
				delivered = true
			}
		}
		return model.Message{Role: "assistant", Content: "Received."}, nil
	})
	a.ChildProvider = func(Provider, profile.AgentProfile) (Provider, string) {
		return turnFunc(func(_ context.Context, history []model.Message, _ []model.Tool, _ func(string)) (model.Message, error) {
			last := history[len(history)-1]
			if last.Role == "user" {
				if last.Content != payload {
					t.Errorf("received %d bytes", len(last.Content))
				}
				return send("parent"), nil
			}
			return model.Message{Role: "assistant", Content: "Mail sent."}, nil
		}), "fixture"
	}
	if err := a.Run(context.Background(), "Start."); err != nil {
		t.Fatal(err)
	}
	if !delivered {
		t.Fatal("parent did not receive the complete child message")
	}
}
