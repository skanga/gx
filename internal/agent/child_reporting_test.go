package agent

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"gx/internal/model"
	"gx/internal/profile"
)

func TestChildReportingRulesAcrossResume(t *testing.T) {
	dir := t.TempDir()
	a := openRecoveryAgent(t, dir, false)
	var reports []string
	configure := func() {
		a.ChildProvider = func(profile.AgentProfile) (Provider, string) {
			return turnFunc(func(context.Context, []model.Message, []model.Tool, func(string)) (model.Message, error) {
				return model.Message{Role: "assistant", Content: "Reviewer finished."}, nil
			}), "fixture"
		}
		a.Provider = turnFunc(func(_ context.Context, msgs []model.Message, _ []model.Tool, _ func(string)) (model.Message, error) {
			last := msgs[len(msgs)-1]
			if last.Role == "user" && strings.HasPrefix(last.Content, "{") {
				return model.Message{Role: "assistant", Calls: []model.Call{{ID: last.Content, Name: "subagent", Arguments: last.Content}}}, nil
			}
			if strings.HasPrefix(last.Content, "Subagent report") {
				reports = append(reports, last.Content)
			}
			return model.Message{Role: "assistant", Content: last.Content}, nil
		})
	}
	configure()
	ctx := context.Background()
	run := func(args string) string {
		t.Helper()
		if err := a.Run(ctx, args); err != nil {
			t.Fatal(err)
		}
		msgs := a.Session.Messages()
		return msgs[len(msgs)-1].Content
	}
	for i, rule := range []string{"bogus", "never", "", "every_turn", "final"} {
		args := map[string]string{"action": "message", "agent": "reviewer", "message": string(rune('a' + i))}
		if rule != "" {
			args["report"] = rule
		}
		b, _ := json.Marshal(args)
		count := len(reports)
		result := run(string(b))
		if rule == "bogus" {
			if a.Session.HasChild("reviewer") || !strings.Contains(result, "report") {
				t.Fatal(result)
			}
			continue
		}
		want := 0
		if rule == "every_turn" || rule == "final" {
			want = 1
		}
		if len(reports)-count != want {
			t.Fatalf("rule %q got %d delegated reports", rule, len(reports)-count)
		}
		if err := a.Session.Close(); err != nil {
			t.Fatal(err)
		}
		a = openRecoveryAgent(t, dir, true)
		configure()
		wantRule := rule
		if wantRule == "" {
			wantRule = "never"
		}
		status := run(`{"action":"status","agent":"reviewer"}`)
		if !strings.Contains(status, "reports "+wantRule) {
			t.Fatal(status)
		}
		if err := a.RunChildPrompt(ctx, a.Session.AgentRoster()[0], "Direct review.", nil); err != nil {
			t.Fatal(err)
		}
		mail := a.Session.PendingChildReports()
		if rule == "every_turn" {
			if len(mail) != 1 || !strings.Contains(mail[0], `"started_by":"user"`) {
				t.Fatal(mail)
			}
			if err := a.ResumeRequest(ctx); err != nil {
				t.Fatal(err)
			}
			if len(reports) != count+2 {
				t.Fatal(reports)
			}
		} else if len(mail) != 0 {
			t.Fatal(mail)
		}
	}
}
