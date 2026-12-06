package agent

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"gx/internal/model"
	"gx/internal/profile"
)

func TestNestedChildReportsAndDirectPrompt(t *testing.T) {
	a, _ := newTestAgent(t, "full-access")
	leadReported := make(chan struct{})
	mainSawHelper := false
	helperSawFollowup := false
	delegate := func(name string) model.Message {
		return model.Message{Role: "assistant", Calls: []model.Call{{ID: name, Name: "subagent", Arguments: `{"request":{"action":"message","agent":"` + name + `","message":"Start ` + name + `."}}`}}}
	}
	answer := func(s string) model.Message { return model.Message{Role: "assistant", Content: s} }
	a.Provider = turnFunc(func(_ context.Context, history []model.Message, _ []model.Tool, _ func(string)) (model.Message, error) {
		last := history[len(history)-1].Content
		switch {
		case last == "Start main.":
			return delegate("lead"), nil
		case strings.Contains(last, "Lead started helper."):
			close(leadReported)
		case strings.Contains(last, "Lead heard helper."):
			mainSawHelper = true
		}
		return answer("Main finished."), nil
	})
	a.ChildProvider = func(profile.AgentProfile) (Provider, string) {
		return turnFunc(func(ctx context.Context, history []model.Message, tools []model.Tool, _ func(string)) (model.Message, error) {
			system, last := history[0].Content, history[len(history)-1].Content
			canDelegate := slices.ContainsFunc(tools, func(tool model.Tool) bool { return tool.Name == "subagent" })
			if strings.Contains(system, `subagent "lead", started by "main"`) {
				if !canDelegate {
					t.Error("lead missing delegation tool")
				}
				switch {
				case last == "Start lead.":
					return delegate("helper"), nil
				case strings.Contains(last, "Helper finished."):
					return answer("Lead heard helper."), nil
				}
				return answer("Lead started helper."), nil
			}
			if canDelegate || !strings.Contains(system, `subagent "helper", started by "lead"`) {
				t.Error("helper has incorrect role or tool menu")
			}
			if last == "Follow up with helper." {
				helperSawFollowup = slices.ContainsFunc(history, func(m model.Message) bool { return m.Content == "Helper finished." })
				return answer("Helper follow-up finished."), nil
			}
			select {
			case <-leadReported:
				return answer("Helper finished."), nil
			case <-ctx.Done():
				return model.Message{}, ctx.Err()
			}
		}), "fixture"
	}
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	if err := a.Run(ctx, "Start main."); err != nil {
		t.Fatal(err)
	}
	tree := a.Session.AgentRoster()
	if !mainSawHelper || len(tree) != 1 || len(tree[0].Agents) != 1 {
		t.Fatalf("main heard helper through lead = %v, agents = %v", mainSawHelper, tree)
	}
	row := tree[0].Agents[0]
	if err := a.RunChildPrompt(ctx, row, "Follow up with helper.", a.Confirm); err != nil {
		t.Fatal(err)
	}
	if !helperSawFollowup {
		t.Fatal("direct follow-up missed helper history")
	}
	for _, m := range a.Session.Messages() {
		if strings.Contains(m.Content, "Follow up with helper.") || strings.Contains(m.Content, "Helper follow-up finished.") {
			t.Fatal("direct prompt leaked to main")
		}
	}
}
