package agent

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"gx/internal/model"
	"gx/internal/profile"
	"gx/internal/session"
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

// A user's close interrupts the delegated turn and drops the next queued
// message. The parent receives one report, even while its own request is open.
func TestUserEndsDelegatedWorkWithQueuedMessage(t *testing.T) {
	for _, action := range []string{"stop", "close"} {
		t.Run(action, func(t *testing.T) { userEndsDelegatedWork(t, action) })
	}
}

func userEndsDelegatedWork(t *testing.T, action string) {
	a, store := newTestAgent(t, "full-access")
	mainReady, childReady, release := make(chan struct{}), make(chan struct{}), make(chan struct{})
	report := make(chan string, 2)
	a.ChildProvider = func(profile.AgentProfile) (Provider, string) {
		return turnFunc(func(ctx context.Context, msgs []model.Message, _ []model.Tool, _ func(string)) (model.Message, error) {
			last := msgs[len(msgs)-1]
			if action == "stop" && last.Content == "First task." {
				return model.Message{Role: "assistant", Calls: []model.Call{toolCall("edit", "write_file", map[string]string{"path": "notes.txt", "content": "partial"})}}, nil
			}
			if last.Content != "First task." && last.ToolCallID != "edit" {
				return model.Message{}, errors.New("queued child message ran")
			}
			close(childReady)
			<-ctx.Done()
			return model.Message{}, ctx.Err()
		}), "fixture"
	}
	a.Provider = turnFunc(func(ctx context.Context, msgs []model.Message, _ []model.Tool, _ func(string)) (model.Message, error) {
		last := msgs[len(msgs)-1]
		switch {
		case last.Content == "Delegate." || last.ToolCallID == "first":
			id, prompt := "first", "First task."
			if last.Role == "tool" {
				id, prompt = "next", "Second task."
			}
			return model.Message{Role: "assistant", Calls: []model.Call{toolCall(id, "subagent", map[string]string{"action": "message", "agent": "worker", "message": prompt})}}, nil
		case last.ToolCallID == "next":
			close(mainReady)
			select {
			case <-release:
			case <-ctx.Done():
				return model.Message{}, ctx.Err()
			}
		default:
			report <- last.Content
		}
		return model.Message{Role: "assistant", Content: "Done."}, nil
	})
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	done := make(chan struct{})
	var runErr error
	go func() { defer close(done); runErr = a.Run(ctx, "Delegate.") }()
	defer func() { cancel(); <-done }()
	for _, ready := range []chan struct{}{mainReady, childReady} {
		select {
		case <-ready:
		case <-done:
			t.Fatal("unexpected early exit", runErr)
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
	row := a.Session.AgentRoster()[0]
	var err error
	if action == "stop" {
		err = a.InterruptListedChild(row.ID)
	} else {
		err = a.CloseListedChild(row, true)
	}
	if err != nil {
		t.Fatal(err)
	}
	if saved := a.Session.PendingChildReports(); len(saved) != 1 {
		t.Fatalf("saved reports before delivery: %v", saved)
	}
	close(release)
	<-done
	if runErr != nil {
		t.Fatal(runErr)
	}
	if len(report) != 1 {
		t.Fatalf("got %d delivered reports", len(report))
	}
	text := <-report
	for _, want := range []string{`"cause":"user_` + action + `"`, `"dropped":1`, `"work_id":"first"`, `"outcome":"cancelled"`} {
		if !strings.Contains(text, want) {
			t.Fatalf("missing %s in %s", want, text)
		}
	}
	if a.Session.HasChild("worker") != (action == "stop") || a.Session.HasPendingForegroundWork() {
		t.Fatal("closed work remained active")
	}
	if action == "stop" && !strings.Contains(text, "Files it changed before it ended: notes.txt") {
		t.Fatalf("missing edit evidence: %s", text)
	}
	id := a.Session.ID()
	if err := a.Session.Close(); err != nil {
		t.Fatal(err)
	}
	a.Session, err = session.OpenID(store, a.Workspace.Root, id)
	if err != nil {
		t.Fatal(err)
	}
	if a.Session.HasPendingForegroundWork() || (a.Session.ChildID("worker") == row.ID) != (action == "stop") {
		t.Fatal("resumed parent has incorrect child state")
	}
}
