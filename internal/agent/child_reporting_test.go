package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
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
		a.ChildProvider = func(Provider, profile.AgentProfile) (Provider, string) {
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
	a.ChildProvider = func(Provider, profile.AgentProfile) (Provider, string) {
		return turnFunc(func(ctx context.Context, msgs []model.Message, _ []model.Tool, _ func(string)) (model.Message, error) {
			last := msgs[len(msgs)-1]
			if last.Content == "First task." {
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
				select {
				case <-childReady:
				case <-ctx.Done():
					return model.Message{}, ctx.Err()
				}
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
	if strings.Contains(text, `"next":`) != (action == "stop") {
		t.Fatalf("incorrect availability: %s", text)
	}
	if !strings.Contains(text, "Files it changed before it ended: notes.txt") {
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

func TestNewChildReceiptListsIdleSiblingsAfterResume(t *testing.T) {
	for _, surface := range []string{"terminal", "acp"} {
		t.Run(surface, func(t *testing.T) { checkChildRosterAfterResume(t, surface) })
	}
}

func checkChildRosterAfterResume(t *testing.T, surface string) {
	a, store := newTestAgent(t, "auto")
	a.HookSurface = surface
	if surface == "acp" {
		if err := a.Workspace.Placement.Set("subagent=toolbox"); err != nil {
			t.Fatal(err)
		}
	}
	for i := 1; i <= 22; i++ {
		name := fmt.Sprintf("reader%d", i)
		c, err := a.Session.OpenChild(name)
		if err != nil {
			t.Fatal(err)
		}
		if err := c.AssignChildWork("Review "+name+".", "", ""); err != nil {
			t.Fatal(err)
		}
		if err := c.Close(); err != nil {
			t.Fatal(err)
		}
	}
	id := a.Session.ID()
	if err := a.Session.Close(); err != nil {
		t.Fatal(err)
	}
	var err error
	a.Session, err = session.OpenID(store, a.Workspace.Root, id)
	if err != nil {
		t.Fatal(err)
	}

	release := make(chan struct{})
	a.ChildProvider = func(Provider, profile.AgentProfile) (Provider, string) {
		return turnFunc(func(ctx context.Context, msgs []model.Message, _ []model.Tool, _ func(string)) (model.Message, error) {
			if msgs[len(msgs)-1].Content == "Hold the first reader." {
				select {
				case <-release:
				case <-ctx.Done():
					return model.Message{}, ctx.Err()
				}
			}
			return model.Message{Role: "assistant", Content: "Finished."}, nil
		}), "fixture"
	}
	var existing, created, firstNote, lastNote, refused string
	a.Provider = turnFunc(func(_ context.Context, msgs []model.Message, tools []model.Tool, _ func(string)) (model.Message, error) {
		last := msgs[len(msgs)-1]
		var note string
		for _, m := range msgs {
			if m.Role == "system" && strings.HasPrefix(m.Content, "Runtime context: your subagents.") {
				note = m.Content
			}
		}
		if last.Content == "Delegate." {
			firstNote = note
			direct := false
			for _, spec := range tools {
				if spec.Name == "subagent" {
					direct = true
				}
			}
			if direct != (surface != "acp") {
				t.Fatalf("direct subagent on %s: %t", surface, direct)
			}
		}
		if last.ToolCallID == "new" {
			lastNote = note
		}
		if last.ToolCallID == "hold" {
			existing = last.Content
			return model.Message{Role: "assistant", Calls: []model.Call{toolCall("busy", "subagent", map[string]string{"action": "message", "agent": "reader1", "message": "Should not run.", "instructions": "Override."})}}, nil
		}
		if last.Content == "Delegate." || last.ToolCallID == "busy" {
			call, name, prompt := "hold", "reader1", "Hold the first reader."
			if last.ToolCallID == "busy" {
				refused = last.Content
				call, name, prompt = "new", "tester", "Test the change."
			}
			request := toolCall(call, "subagent", map[string]string{"action": "message", "agent": name, "message": prompt, "report": "never"})
			if surface == "acp" {
				request.Name = "toolbox"
				request.Arguments = `{"run":"subagent","arguments":` + request.Arguments + "}"
			}
			return model.Message{Role: "assistant", Calls: []model.Call{request}}, nil
		}
		if last.ToolCallID == "new" {
			created = last.Content
			close(release)
		}
		return model.Message{Role: "assistant", Content: "Done."}, nil
	})
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := a.Run(ctx, "Delegate."); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(refused, `"error_code":"child_busy"`) {
		t.Fatal(refused)
	}
	if existing == "" || strings.Contains(existing, "Idle subagents") || strings.Contains(existing, "no history") {
		t.Fatal(existing)
	}
	var result struct{ Result string }
	if err := json.Unmarshal([]byte(created), &result); err != nil {
		t.Fatal(err)
	}
	var rows []string
	for i := 2; i <= 9; i++ {
		rows = append(rows, fmt.Sprintf("- reader%d: Review reader%d.", i, i))
	}
	want := "tester is new and starts with no history. Idle subagents, each with its own context:\n" + strings.Join(rows, "\n") + "\n- and 13 more\nGive related work"
	if !strings.Contains(result.Result, want) {
		t.Fatal(result.Result)
	}
	if !strings.Contains(firstNote, "- reader1: idle. For: Review reader1.") || !strings.Contains(firstNote, "- reader20: idle.") || !strings.Contains(firstNote, "- and 2 more; status lists every one.") {
		t.Fatal(firstNote)
	}
	if surface == "acp" {
		if !strings.Contains(lastNote, "- reader1: working.") || !strings.Contains(lastNote, "- and 3 more; status lists every one.") {
			t.Fatal(lastNote)
		}
	} else if lastNote != firstNote {
		t.Fatal("team note changed during a terminal turn", lastNote)
	}
	for _, m := range a.Session.Messages() {
		if strings.HasPrefix(m.Content, "Runtime context: your subagents.") {
			t.Fatal("team note persisted as conversation history")
		}
	}
}

// Unread feedback starts the next work after the first reply finishes.
func TestChildReportAfterParentFeedback(t *testing.T) {
	for _, end := range []string{"completed", "failed", "tool"} {
		t.Run(end, func(t *testing.T) { testChildReportAfterFeedback(t, end) })
	}
}

func testChildReportAfterFeedback(t *testing.T, end string) {
	a, store := newTestAgent(t, "full-access")
	started := make(chan struct{})
	release := make(chan struct{})
	a.ChildProvider = func(Provider, profile.AgentProfile) (Provider, string) {
		return turnFunc(func(ctx context.Context, msgs []model.Message, _ []model.Tool, _ func(string)) (model.Message, error) {
			last := msgs[len(msgs)-1]
			switch {
			case last.Content == "First":
				close(started)
				select {
				case <-release:
				case <-ctx.Done():
					return model.Message{}, ctx.Err()
				}
				switch end {
				case "failed":
					return model.Message{}, errors.New("first request failed")
				case "tool":
					return model.Message{Role: "assistant", Calls: []model.Call{toolCall("probe", "list_files", map[string]string{})}}, nil
				}
				return model.Message{Role: "assistant", Content: "First finished."}, nil
			case last.Content == "Second" && end != "tool" || end == "tool" && strings.Contains(last.Content, "<parent_agent_steering>") && strings.Contains(last.Content, "Second"):
				return model.Message{Role: "assistant", Content: "Recording the findings.", Calls: []model.Call{toolCall("edit", "write_file", map[string]string{"path": "findings.txt", "content": "observed"})}}, nil
			case last.ToolCallID == "edit":
				return model.Message{}, errors.New("fixture request failed")
			default:
				return model.Message{}, fmt.Errorf("unexpected child request %q", last.Content)
			}
		}), "fixture"
	}
	a.Provider = turnFunc(func(ctx context.Context, msgs []model.Message, _ []model.Tool, _ func(string)) (model.Message, error) {
		last := msgs[len(msgs)-1]
		if last.Content == "Delegate." || last.ToolCallID == "First" {
			task := "First"
			if last.ToolCallID == "First" {
				select {
				case <-started:
				case <-ctx.Done():
					return model.Message{}, ctx.Err()
				}
				task = "Second"
			}
			return model.Message{Role: "assistant", Calls: []model.Call{toolCall(task, "subagent", map[string]string{"action": "message", "agent": "writer", "message": task})}}, nil
		}
		if last.ToolCallID == "Second" {
			if !strings.Contains(last.Content, `"delivery":"queued"`) {
				return model.Message{}, fmt.Errorf("unexpected receipt %s", last.Content)
			}
			close(release)
		}
		return model.Message{Role: "assistant", Content: "Done."}, nil
	})
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := a.Run(ctx, "Delegate."); err != nil {
		t.Fatal(err)
	}
	id := a.Session.ID()
	if err := a.Session.Close(); err != nil {
		t.Fatal(err)
	}
	var err error
	a.Session, err = session.OpenID(store, a.Workspace.Root, id)
	if err != nil {
		t.Fatal(err)
	}
	var reports []session.ChildReport
	for _, m := range a.Session.Messages() {
		if m.Role != "user" || !strings.HasPrefix(m.Content, "Subagent report (") {
			continue
		}
		_, payload, _ := strings.Cut(m.Content, "\n")
		var r session.ChildReport
		if err := json.Unmarshal([]byte(payload), &r); err != nil {
			t.Fatal(err)
		}
		reports = append(reports, r)
	}
	lastID := "Second"
	if end == "tool" {
		lastID = "First"
		if len(reports) != 1 {
			t.Fatalf("feedback started another turn: %+v", reports)
		}
	} else if len(reports) != 2 || reports[0].WorkID != "First" || reports[0].Outcome != end || reports[0].Next != "" ||
		end == "completed" && reports[0].Output != "First finished." {
		t.Fatalf("unexpected reports: %+v", reports)
	}
	if r := reports[len(reports)-1]; r.WorkID != lastID || r.Outcome != "failed" || !strings.HasPrefix(r.Next, "writer is idle now and keeps this conversation.") ||
		!strings.Contains(r.Output, "fixture request failed") || !strings.Contains(r.Output, "Partial result:\nRecording the findings.") ||
		!strings.Contains(r.Output, "Files it changed before it ended: findings.txt") {
		t.Fatal(r)
	}
}

type startupRestart struct {
	pause   func(func() error) error
	pending bool
}

func (r *startupRestart) Pending() bool            { return r.pending }
func (*startupRestart) Requested() <-chan struct{} { return nil }
func (*startupRestart) Paused(string) bool         { return false }
func (r *startupRestart) Pause(_ context.Context, _ string, _ <-chan struct{}, save func() error) error {
	return r.pause(save)
}

func TestUpgradeOvertakesChildStartup(t *testing.T) {
	dir := t.TempDir()
	a := openRecoveryAgent(t, dir, false)
	ctx, cancel := context.WithCancelCause(context.Background())
	defer cancel(nil)
	restart := &startupRestart{pause: func(save func() error) error {
		if err := save(); err != nil {
			return err
		}
		deadline := time.Now().Add(5 * time.Second)
		for len(a.Session.PendingChildTasks()) != 0 {
			if time.Now().After(deadline) {
				return errors.New("child startup did not settle")
			}
			time.Sleep(time.Millisecond)
		}
		cancel(ErrSessionClosing)
		return ctx.Err()
	}}
	a.UpdateRestart = restart
	var requests int
	a.ChildProvider = func(Provider, profile.AgentProfile) (Provider, string) {
		// The message passed the parent-side check before worker setup.
		restart.pending = true
		return turnFunc(func(context.Context, []model.Message, []model.Tool, func(string)) (model.Message, error) {
			requests++
			return model.Message{Role: "assistant", Content: "ran"}, nil
		}), "fixture"
	}
	var reports []string
	a.Provider = turnFunc(func(_ context.Context, msgs []model.Message, _ []model.Tool, _ func(string)) (model.Message, error) {
		last := msgs[len(msgs)-1]
		if last.Content == "delegate" {
			return model.Message{Role: "assistant", Calls: []model.Call{{ID: "start", Name: "subagent", Arguments: `{"action":"message","agent":"solo","message":"check the file","report":"never"}`}}}, nil
		}
		if strings.HasPrefix(last.Content, "Subagent report") {
			reports = append(reports, last.Content)
		}
		return model.Message{Role: "assistant", Content: "done"}, nil
	})
	if err := a.Run(ctx, "delegate"); !errors.Is(err, context.Canceled) {
		t.Fatalf("handoff: %v", err)
	}
	if len(reports) != 0 {
		t.Fatalf("parent received report before relaunch: %v", reports)
	}
	if err := a.Session.Close(); err != nil {
		t.Fatal(err)
	}
	reopened := openRecoveryAgent(t, dir, true)
	reopened.Provider, reopened.ChildProvider = a.Provider, a.ChildProvider
	if err := reopened.ResumeRequest(context.Background()); err != nil {
		t.Fatal(err)
	}
	if mail := reopened.Session.PendingChildReports(); len(mail) != 0 {
		t.Fatalf("already delivered reports still pending: %v", mail)
	}
	if work, err := reopened.Session.SavedChildWork("solo"); err != nil || work.Outcome != "failed" {
		t.Fatalf("saved child status: %+v, %v", work, err)
	}
	if requests != 0 || len(reports) != 1 || !strings.Contains(reports[0], "gx is restarting for an upgrade. It never ran.") || !strings.Contains(reports[0], `"outcome":"failed"`) {
		t.Fatalf("child requests %d, parent reports %v", requests, reports)
	}
}

func TestReadyChildReportReplacesEmptyReplyNudge(t *testing.T) {
	dir := t.TempDir()
	a := openRecoveryAgent(t, dir, false)
	a.ChildProvider = func(Provider, profile.AgentProfile) (Provider, string) {
		return turnFunc(func(context.Context, []model.Message, []model.Tool, func(string)) (model.Message, error) {
			return model.Message{Role: "assistant", Content: "Child supplied the evidence."}, nil
		}), "fixture"
	}
	parentCalls := 0
	a.Provider = turnFunc(func(ctx context.Context, history []model.Message, _ []model.Tool, _ func(string)) (model.Message, error) {
		parentCalls++
		switch parentCalls {
		case 1:
			call := model.Call{ID: "reporter", Name: "subagent", Arguments: `{"action":"message","agent":"reviewer","message":"Find evidence.","report":"final"}`}
			return model.Message{Role: "assistant", Calls: []model.Call{call}}, nil
		case 2:
			for len(a.Session.PendingChildReports()) == 0 {
				select {
				case <-ctx.Done():
					return model.Message{}, ctx.Err()
				case <-time.After(time.Millisecond):
				}
			}
			raw := "OTHER"
			return model.Message{Role: "assistant", OtherFinish: &raw}, nil
		case 3:
			last := history[len(history)-1]
			if last.Role != "user" || !last.ChildMail || !strings.Contains(last.Content, "Child supplied the evidence.") {
				t.Fatal(last)
			}
			for _, m := range history {
				if m.Content == model.EmptyReplyPrompt || m.Content == "Done." {
					t.Fatalf("unexpected history item: %+v", m)
				}
			}
			return model.Message{Role: "assistant", Content: "Parent finished."}, nil
		default:
			t.Fatal("unexpected parent request", parentCalls)
			return model.Message{}, nil
		}
	})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := a.Run(ctx, "Consult a reviewer."); err != nil {
		t.Fatal(err)
	}
	if parentCalls != 3 || len(a.Session.PendingChildReports()) != 0 {
		t.Fatal(parentCalls, a.Session.PendingChildReports())
	}
	messages := a.Session.Messages()
	if m := messages[len(messages)-2]; m.Role != "steering" || !m.ChildMail {
		t.Fatal(m)
	}
}
