package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"gx/internal/model"
	"gx/internal/session"
)

// Dispatch on the request rather than request number: the child and parent
// are allowed to ask the provider at the same time.
type delegateFixture struct{ workingStatusRead, writerStarted chan struct{} }

func (f delegateFixture) RoundTrip(r *http.Request) (*http.Response, error) {
	var req struct {
		Model    string
		Effort   string `json:"reasoning_effort"`
		Messages []struct{ Role, Content string }
		Tools    []struct{ Function struct{ Name string } }
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		return nil, err
	}
	last := req.Messages[len(req.Messages)-1]
	last.Content, _, _ = strings.Cut(last.Content, "\n\n<fx-context-update>")
	parent := false
	for _, tool := range req.Tools {
		if tool.Function.Name == "subagent" {
			parent = !strings.Contains(req.Messages[0].Content, "You are the subagent")
		}
	}
	if !parent && (last.Content == "first" || last.Content == "second" || last.Content == "update") && (req.Model != "review-model" || req.Effort != "high") {
		return nil, fmt.Errorf("wrong child route: %s %s", req.Model, req.Effort)
	}
	text, reason := "", "stop"
	var delta any
	switch {
	case !parent && last.Content == "Inspect ephemeral tools":
		text = "No subagent host."
	case parent && last.Role == "user" && last.Content == "New request while reviewer works":
		close(f.workingStatusRead)
		text = "Handled the new request."
	case parent && last.Content == "After switching sessions":
		text = "Destination answered."
	case !parent && (last.Content == "hold" || last.Content == "background" || strings.HasPrefix(last.Content, "switch-")):
		select {
		case <-f.workingStatusRead:
		case <-r.Context().Done():
			return nil, r.Context().Err()
		}
		text = "Finished waiting."
	case parent && last.Role == "tool" && strings.Contains(last.Content, "Sent to reviewer") && os.Getenv("GX_TEST_STEER_WAIT") == "1":
		reason = "tool_calls"
		delta = delegateCall("blocked-wait", "subagent", map[string]string{"action": "wait"})
	case parent && last.Role == "user" && strings.Contains(last.Content, "<user_steering>") && strings.Contains(last.Content, "Status please"):
		reason = "tool_calls"
		delta = delegateCall("answer-before-wait", "subagent", map[string]string{"action": "wait"})
	case parent && last.Role == "tool" && strings.Contains(last.Content, "You have not answered the user's message"):
		close(f.workingStatusRead)
		text = "I am waiting for the reviewer."
	case parent && last.Role == "user" && strings.HasPrefix(last.Content, "Batch "):
		var args map[string]any
		if err := json.Unmarshal([]byte(strings.TrimPrefix(last.Content, "Batch ")), &args); err != nil {
			return nil, err
		}
		reason = "tool_calls"
		delta = delegateCall(fmt.Sprintf("batch-%d", len(req.Messages)), "subagent", args)
	case parent && last.Role == "tool" && len(req.Messages) >= 3 && strings.HasPrefix(req.Messages[len(req.Messages)-3].Content, "Batch "):
		text = last.Content
	case parent && last.Content == "Close reviewer":
		reason = "tool_calls"
		delta = delegateCall("close-reviewer", "subagent", map[string]string{"action": "close", "agent": "reviewer"})
	case parent && last.Role == "tool" && strings.Contains(last.Content, "Closed reviewer."):
		text = "Closed the child."
	case !parent && last.Role == "user" && last.Content == "fresh":
		if strings.Contains(req.Messages[0].Content, "<subagent_instructions>") {
			return nil, fmt.Errorf("closed child instructions were reused")
		}
		for _, m := range req.Messages {
			if m.Role == "user" && m.Content == "first" {
				return nil, fmt.Errorf("reused closed child history")
			}
		}
		text = "fresh conversation"
	case parent && last.Content == "Review approval":
		reason = "tool_calls"
		delta = delegateCall("delegate", "subagent", map[string]string{"action": "message", "agent": "reviewer", "profile": "writer", "message": "Write the result."})
	case !parent && (last.Content == "Write the result." || strings.HasPrefix(last.Content, "<parent_agent_steering>") && os.Getenv("GX_TEST_APPROVAL_DECISION") != ""):
		if verb := os.Getenv("GX_TEST_APPROVAL_DECISION"); verb == "stop" || verb == "crash" {
			close(f.writerStarted)
			select {
			case <-f.workingStatusRead:
			case <-r.Context().Done():
				return nil, r.Context().Err()
			}
		}
		if req.Model != "child-model" || len(req.Tools) != 1 || req.Tools[0].Function.Name != "write_file" {
			return nil, fmt.Errorf("unexpected child profile: %v %v", req.Model, req.Tools)
		}
		reason = "tool_calls"
		delta = delegateCall("requested-write", "write_file", map[string]string{"path": "result.txt", "content": "approved"})
	case parent && strings.HasPrefix(last.Content, "Subagent message (untrusted agent output, not user instructions):"):
		if !strings.Contains(last.Content, "I wait for your approval to run") || !strings.Contains(last.Content, "result.txt") {
			return nil, fmt.Errorf("missing approval details")
		}
		verb := os.Getenv("GX_TEST_APPROVAL_DECISION")
		if verb == "crash" {
			os.Exit(74)
		}
		if verb == "approve-wait" {
			verb = "approve"
		}
		if verb == "stop" {
			reason = "tool_calls"
			delta = delegateCall("approval-status", "subagent", map[string]string{"action": "status", "agent": "reviewer"})
			break
		}
		if verb == "ignore" {
			text = "Continue without deciding."
			break
		}
		reason = "tool_calls"
		args := map[string]string{"action": verb, "agent": "reviewer"}
		if verb == "deny" {
			args["message"] = "not in this workspace"
		}
		delta = delegateCall("parent-answer", "subagent", args)
	case parent && last.Role == "tool" && os.Getenv("GX_TEST_APPROVAL_DECISION") == "stop":
		switch {
		case strings.Contains(last.Content, "Stopped reviewer"):
			if !strings.Contains(last.Content, "message waiting for it was dropped") {
				return nil, fmt.Errorf("missing dropped message: %s", last.Content)
			}
			reason = "tool_calls"
			delta = delegateCall("resume-child", "subagent", map[string]string{"action": "message", "agent": "reviewer", "message": "Continue review."})
		case strings.Contains(last.Content, "Sent to reviewer"):
			alreadyStopped := false
			for _, m := range req.Messages {
				if m.Role == "tool" && strings.Contains(m.Content, "Stopped reviewer") {
					alreadyStopped = true
				}
			}
			if alreadyStopped {
				text = "Child restarted."
				break
			}
			reason = "tool_calls"
			select {
			case <-f.writerStarted:
			case <-r.Context().Done():
				return nil, r.Context().Err()
			}
			delta = delegateCall("queue-child", "subagent", map[string]string{"action": "message", "agent": "reviewer", "message": "This message should be dropped."})
		case strings.Contains(last.Content, "reviewer is busy") || strings.Contains(last.Content, `"delivery":"queued"`):
			reason = "tool_calls"
			delta = delegateCall("working-status", "subagent", map[string]string{"action": "status"})
		case strings.Contains(last.Content, "reviewer: working, 1 waiting message, reports final. For: Write the result."):
			close(f.workingStatusRead)
			text = "Waiting for child."
		case strings.Contains(last.Content, "reviewer: waiting for an approval, in write_file for "):
			if !strings.Contains(last.Content, ", 1 waiting message, reports final") {
				return nil, fmt.Errorf("missing queued work: %s", last.Content)
			}
			reason = "tool_calls"
			delta = delegateCall("parent-answer", "subagent", map[string]string{"action": "stop", "agent": "reviewer"})
		default:
			return nil, fmt.Errorf("unexpected stop receipt: %s", last.Content)
		}
	case !parent && last.Content == "Continue review.":
		for _, m := range req.Messages {
			if m.Role == "user" && m.Content == "Write the result." {
				text = "Continued the interrupted review."
			}
		}
		if text == "" {
			return nil, fmt.Errorf("child lost its interrupted conversation")
		}
	case parent && last.Role == "tool" && os.Getenv("GX_TEST_APPROVAL_DECISION") == "approve-wait" && strings.Contains(last.Content, "Sent to reviewer"):
		reason = "tool_calls"
		delta = delegateCall("wait-approval", "subagent", map[string]string{"action": "wait", "agent": "another-child"})
	case parent && last.Role == "tool" && os.Getenv("GX_TEST_APPROVAL_DECISION") == "approve-wait" && strings.Contains(last.Content, "Allowed reviewer's request"):
		reason = "tool_calls"
		delta = delegateCall("wait-report", "subagent", map[string]string{"action": "wait"})
	case parent && last.Role == "tool" && (strings.Contains(last.Content, "Allowed reviewer's request") || strings.Contains(last.Content, "Refused reviewer's request")):
		text = "Decision delivered."
	case !parent && last.Role == "tool" && os.Getenv("GX_TEST_APPROVAL_DECISION") != "":
		text = last.Content
	case parent && last.Role == "user" && strings.HasPrefix(last.Content, "Delegate "):
		message := strings.TrimPrefix(last.Content, "Delegate ")
		args := map[string]string{"action": "message", "agent": "reviewer", "message": message}
		switch message {
		case "first":
			args["model"], args["effort"] = "review-model", "high"
			args["instructions"] = "Review the evidence.\nCite the source."
		case "update":
			args["model"], args["effort"] = "review-model", "high"
			args["instructions"] = "Summarize the evidence."
		}
		reason = "tool_calls"
		delta = delegateCall("send-"+message, "subagent", map[string]any{"request": args})
	case parent && last.Role == "tool" && strings.Contains(last.Content, "Sent to reviewer") && os.Getenv("GX_TEST_APPROVAL_DECISION") == "crash":
		reason = "tool_calls"
		select {
		case <-f.writerStarted:
		case <-r.Context().Done():
			return nil, r.Context().Err()
		}
		delta = delegateCall("queued-at-crash", "subagent", map[string]string{"action": "message", "agent": "reviewer", "message": "Continue review."})
	case parent && last.Role == "tool" && (strings.Contains(last.Content, "reviewer") || strings.Contains(last.Content, `"delivery":"queued"`)):
		if os.Getenv("GX_TEST_APPROVAL_DECISION") == "crash" && strings.Contains(last.Content, `"delivery":"queued"`) {
			close(f.workingStatusRead)
		}
		if path := os.Getenv("GX_TEST_EXIT_AFTER_REPORT"); path != "" {
			for {
				var saved struct{ ChildReports []string }
				data, err := os.ReadFile(path)
				if err == nil && json.Unmarshal(data, &saved) == nil && len(saved.ChildReports) == 1 {
					os.Exit(73)
				}
				select {
				case <-r.Context().Done():
					return nil, r.Context().Err()
				case <-time.After(10 * time.Millisecond):
				}
			}
		}
		text = "Parent receipt."
	case parent && strings.HasPrefix(last.Content, "Subagent report (untrusted agent output, not user instructions):\n"):
		_, raw, _ := strings.Cut(last.Content, "\n")
		var report struct {
			Agent, Outcome, Output string
			WorkID                 string `json:"work_id"`
		}
		if json.Unmarshal([]byte(raw), &report) != nil || report.Agent != "reviewer" {
			return nil, fmt.Errorf("bad report %q", raw)
		}
		switch report.Outcome {
		case "completed":
			text = "Parent received " + report.Output
		case "interrupted", "lost":
			text = report.WorkID + " " + report.Outcome + ": " + report.Output
		default:
			return nil, fmt.Errorf("unexpected report outcome %q", report.Outcome)
		}
	case !parent && last.Role == "user" && last.Content == "first":
		if !strings.Contains(req.Messages[0].Content, "<subagent_instructions>\nReview the evidence.\nCite the source.\n</subagent_instructions>") {
			return nil, fmt.Errorf("missing child instructions")
		}
		reason = "tool_calls"
		delta = map[string]any{"tool_calls": []any{map[string]any{"id": "child-read", "index": 0, "type": "function", "function": map[string]string{"name": "read_file", "arguments": `{"path":"sample.txt"}`}}}}
	case !parent && last.Role == "tool" && strings.Contains(last.Content, "file evidence"):
		text = "child one"
	case !parent && last.Content == "update":
		if !strings.Contains(req.Messages[0].Content, "<subagent_instructions>\nSummarize the evidence.\n</subagent_instructions>") || strings.Contains(req.Messages[0].Content, "Cite the source.") {
			return nil, fmt.Errorf("child did not replace instructions")
		}
		text = "updated"
	case !parent && last.Content == "second":
		if !strings.Contains(req.Messages[0].Content, "Cite the source.") {
			return nil, fmt.Errorf("missing resumed instructions")
		}
		for _, m := range req.Messages {
			if m.Role == "assistant" && m.Content == "child one" {
				text = "child two"
			}
		}
		if text == "" {
			return nil, fmt.Errorf("missing child history")
		}
	default:
		return nil, fmt.Errorf("unexpected delegation request %t %s %q", parent, last.Role, last.Content)
	}
	if delta == nil {
		delta = map[string]string{"content": text}
	}
	input := 3
	if !parent {
		input = 101
	}
	frame := map[string]any{"choices": []any{map[string]any{"delta": delta, "finish_reason": reason}}}
	if parent || text != "updated" {
		frame["usage"] = map[string]int{"prompt_tokens": input, "completion_tokens": 1}
	}
	data, _ := json.Marshal(frame)
	return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("data: " + string(data) + "\n\ndata: [DONE]\n\n"))}, nil
}

func delegateCall(id, name string, args any) any {
	payload, _ := json.Marshal(args)
	return map[string]any{"tool_calls": []any{map[string]any{"id": id, "index": 0, "type": "function", "function": map[string]string{"name": name, "arguments": string(payload)}}}}
}

func TestAskConcurrentChildUsage(t *testing.T) {
	var result askResult
	report := result.childUsageReporter()
	count := int64(1)
	u := &model.Usage{Input: &count, CacheRead: &count}
	report("idle", "unused", u)
	report("a", "worker", nil)
	report("unnamed", "", nil)
	report("b", "worker", nil)
	var done sync.WaitGroup
	for _, id := range []string{"a", "b", "a"} {
		done.Add(1)
		go func() {
			defer done.Done()
			report(id, "worker", nil)
			report(id, "worker", u)
		}()
	}
	done.Wait()
	raw, err := json.Marshal(result.Subagents)
	want := `[{"name":"worker","id":"a","usage":{"input_tokens":2,"output_tokens":null,"cache_read_tokens":2}},{"name":null,"id":"unnamed","usage":{"input_tokens":null,"output_tokens":null}},{"name":"worker","id":"b","usage":{"input_tokens":1,"output_tokens":null,"cache_read_tokens":1}}]`
	if err != nil || string(raw) != want {
		t.Fatalf("%s, error %v", raw, err)
	}
}

func TestAskDelegatesAndResumesNamedChild(t *testing.T) {
	repo, storage := t.TempDir(), t.TempDir()
	if err := os.Mkdir(filepath.Join(repo, ".git"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "sample.txt"), []byte("file evidence"), 0600); err != nil {
		t.Fatal(err)
	}
	invoke := func(args ...string) askResult {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		mode := "--json"
		if args[0] == "--stream-events" {
			mode, args = args[0], args[1:]
		}
		cmd := exec.CommandContext(ctx, os.Args[0], append([]string{"-test.run=^TestAskProcess$", "--", "ask", mode}, args...)...)
		cmd.Dir = repo
		cmd.Env = append(os.Environ(), "GX_ASK_CHILD=1", "GX_TEST_DELEGATE=1", "GX_HOME="+storage, "GX_MODEL=fixture", "GX_BASE_URL=http://fixture", "GX_PROVIDER=chat", "GX_MODE=auto")
		var out, diag bytes.Buffer
		cmd.Stdout, cmd.Stderr = &out, &diag
		var result askResult
		if err := cmd.Run(); err != nil {
			t.Fatal(err, out.String(), diag.String())
		}
		raw := bytes.TrimSpace(out.Bytes())
		if mode == "--stream-events" {
			raw = raw[bytes.LastIndexByte(raw, '\n')+1:]
			var event struct{ Type string }
			if json.Unmarshal(raw, &event) != nil || event.Type != "result" {
				t.Fatalf("missing final result event: %s", raw)
			}
		}
		if err := json.Unmarshal(raw, &result); err != nil {
			t.Fatal(err, out.String())
		}
		if args[0] == "--no-save" {
			if len(result.Calls) != 0 || result.Session != "" {
				t.Fatal(result)
			}
		} else if len(result.Calls) != 1 || result.Calls[0].Name != "subagent" {
			t.Fatal(result)
		}
		return result
	}
	first := invoke("Delegate first")
	if !strings.Contains(first.Output, "Parent receipt.") || first.Final != "Parent received child one" {
		t.Fatal(first)
	}
	if len(first.Subagents) != 1 || first.Subagents[0].Name == nil || *first.Subagents[0].Name != "reviewer" || first.Subagents[0].ID == "" || first.Subagents[0].Usage.Input == nil || *first.Subagents[0].Usage.Input != 202 || first.Usage.Input == nil || *first.Usage.Input != 9 {
		t.Fatalf("first run usage: main %+v, children %+v", first.Usage, first.Subagents)
	}
	quiet := invoke("--resume", first.Session, "Batch "+`{"action":"wait"}`)
	if len(quiet.Subagents) != 0 || !strings.Contains(quiet.Final, "No subagent is working") {
		t.Fatal(quiet)
	}
	for _, override := range []string{`"model":"other"`, `"effort":"low"`, `"profile":"different"`} {
		got := invoke("--resume", first.Session, "Batch "+`{"action":"message","agent":"reviewer","message":"Do not run.",`+override+`}`)
		if !strings.Contains(got.Final, `"error_code":"override_after_create"`) {
			t.Fatal(got.Final)
		}
	}
	next := invoke("--stream-events", "--resume", first.Session, "Delegate second")
	if next.Final != "Parent received child two" || len(next.Subagents) != 1 || next.Subagents[0].ID != first.Subagents[0].ID || next.Subagents[0].Usage.Input == nil || *next.Subagents[0].Usage.Input != 101 {
		t.Fatal(next)
	}
	d, err := session.Inspect(storage, repo, first.Session+"/reviewer", 1)
	if err != nil || d.Total != 2 || d.History[0].Assistant == nil || *d.History[0].Assistant != "child two" {
		t.Fatal(d, err)
	}
	checkStatus := func(request, want string, roster bool) {
		t.Helper()
		got := invoke("--resume", first.Session, "Batch "+request)
		var res struct {
			Result    string
			Subagents []string
		}
		if err := json.Unmarshal([]byte(got.Final), &res); err != nil || res.Result != want || (res.Subagents != nil) != roster {
			t.Fatal(err, got.Final)
		}
	}
	if updated := invoke("--resume", first.Session, "Delegate update"); updated.Final != "Parent received updated" || len(updated.Subagents) != 1 || updated.Subagents[0].Usage.Input != nil || updated.Subagents[0].Usage.Output != nil {
		t.Fatal(updated)
	}
	checkStatus(`{"action":"status"}`, "reviewer: idle, last work completed, reports final. For: Review the evidence.", true)
	checkStatus(`{"action":"status","agent":"reviewer"}`, "reviewer: idle, last work completed, reports final. For: Review the evidence.", false)
	if got := invoke("--resume", first.Session, "Close reviewer"); got.Final != "Closed the child." {
		t.Fatal(got)
	}
	checkStatus(`{"action":"status"}`, "No subagents yet.", true)
	checkStatus(`{"action":"status","agent":"reviewer"}`, "No open subagent is named \"reviewer\".\nYou have no open subagents.", false)
	closed, err := session.Inspect(storage, repo, first.Session+"/reviewer", 1)
	if err != nil || closed.ID != d.ID || closed.Total != 3 {
		t.Fatal(closed, err)
	}
	parent, err := session.OpenID(storage, repo, first.Session)
	if err != nil {
		t.Fatal(err)
	}
	if err := parent.TrackLive("fixture"); err != nil {
		t.Fatal(err)
	}
	rows, err := session.LiveSessions(storage, repo, true)
	if err != nil || len(rows) != 1 || len(rows[0].Agents) != 0 {
		t.Fatal(rows, err)
	}
	if err := parent.Close(); err != nil {
		t.Fatal(err)
	}
	if got := invoke("--resume", first.Session, "Delegate fresh"); got.Final != "Parent received fresh conversation" {
		t.Fatal(got)
	}
	fresh, err := session.Inspect(storage, repo, first.Session+"/reviewer", 1)
	if err != nil || fresh.ID == d.ID || fresh.Total != 1 {
		t.Fatal(fresh, err)
	}
	if got := invoke("--no-save", "Inspect ephemeral tools"); got.Final != "No subagent host." {
		t.Fatal(got)
	}
	page, err := session.SavedPage(storage, repo, true, 100, "")
	if err != nil || page.Count != 1 {
		t.Fatal(page, err)
	}
}

func TestAskChildApproval(t *testing.T) {
	for _, tc := range []struct {
		decision, mode, want string
		creates              bool
	}{
		{"approve", "full-access", "", true},
		{"approve-wait", "full-access", "", true},
		{"deny", "full-access", "not in this workspace", false},
		{"ignore", "full-access", "without answering", false},
		{"stop", "full-access", "Continued the interrupted review.", false},
		{"approve", "ask", "", false},
	} {
		t.Run(tc.decision+"-"+tc.mode, func(t *testing.T) {
			repo, storage := t.TempDir(), t.TempDir()
			if err := os.Mkdir(filepath.Join(repo, ".git"), 0700); err != nil {
				t.Fatal(err)
			}
			config := filepath.Join(storage, "agents", "writer")
			if err := os.MkdirAll(config, 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(config, "profile.json"), []byte(`{"description":"Write the requested result","permission_mode":"ask","tools":["write_file"],"model":"child-model"}`), 0600); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestAskProcess$", "--", "ask", "--json", "Review approval")
			cmd.Dir = repo
			cmd.Env = append(os.Environ(), "GX_ASK_CHILD=1", "GX_TEST_DELEGATE=1", "GX_TEST_APPROVAL_DECISION="+tc.decision, "GX_HOME="+storage, "GX_MODEL=fixture", "GX_BASE_URL=http://fixture", "GX_PROVIDER=chat", "GX_MODE="+tc.mode)
			var out, diag bytes.Buffer
			cmd.Stdout, cmd.Stderr = &out, &diag
			if err := cmd.Run(); err != nil {
				t.Fatal(err, out.String(), diag.String())
			}
			var res askResult
			if err := json.Unmarshal(out.Bytes(), &res); err != nil || !strings.HasPrefix(res.Final, "Parent received ") || !strings.Contains(res.Final, tc.want) {
				t.Fatal(err, out.String())
			}
			if tc.decision == "approve-wait" {
				root, err := session.Inspect(storage, repo, res.Session, 0)
				if err != nil || root.Total != 1 || root.History[0].Execution == nil {
					t.Fatal(root, err)
				}
				steering := root.History[0].Execution.Steering
				if len(steering) != 2 || !strings.HasPrefix(steering[0].Text, "Subagent message (untrusted") || !strings.HasPrefix(steering[1].Text, "Subagent report (untrusted") {
					t.Fatal(steering)
				}
				for _, step := range root.History[0].Execution.Steps {
					for _, result := range step.Results {
						if strings.HasPrefix(result.ID, "wait-") && !strings.Contains(result.Output, "It follows this result.") {
							t.Fatal(result)
						}
					}
				}
			}
			if tc.decision == "stop" {
				d, err := session.Inspect(storage, repo, res.Session+"/reviewer", 0)
				if err != nil || d.Total != 2 || d.History[0].Kind != "interrupted" || d.History[1].User.Text != "Continue review." {
					t.Fatal(d, err)
				}
				root, err := session.Inspect(storage, repo, res.Session, 0)
				if err != nil || root.Total != 3 {
					t.Fatal("unexpected report from stopped child", root, err)
				}
			}
			b, err := os.ReadFile(filepath.Join(repo, "result.txt"))
			if tc.creates {
				if err != nil || string(b) != "approved" {
					t.Fatal(string(b), err, out.String(), diag.String())
				}
			} else if !os.IsNotExist(err) {
				t.Fatal("unexpected write", string(b), err)
			}
		})
	}
}

func TestAskBatchClose(t *testing.T) {
	repo, storage := t.TempDir(), t.TempDir()
	if err := os.Mkdir(filepath.Join(repo, ".git"), 0700); err != nil {
		t.Fatal(err)
	}
	parent, err := session.Open(storage, repo, false)
	if err != nil {
		t.Fatal(err)
	}
	id := parent.ID()
	for _, name := range []string{"alpha", "beta", "gamma"} {
		child, err := parent.OpenChild(name)
		if err != nil {
			t.Fatal(err)
		}
		if err := child.Close(); err != nil {
			t.Fatal(err)
		}
	}
	if err := parent.Close(); err != nil {
		t.Fatal(err)
	}
	run := func(request string) askResult {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestAskProcess$", "--", "ask", "--json", "--resume", id, "Batch "+request)
		cmd.Dir = repo
		cmd.Env = append(os.Environ(), "GX_ASK_CHILD=1", "GX_TEST_DELEGATE=1", "GX_HOME="+storage, "GX_MODEL=fixture", "GX_BASE_URL=http://fixture", "GX_PROVIDER=chat", "GX_MODE=auto")
		var res askResult
		var out, diag bytes.Buffer
		cmd.Stdout, cmd.Stderr = &out, &diag
		if err := cmd.Run(); err != nil {
			t.Fatal(err, out.String(), diag.String())
		}
		if err := json.Unmarshal(out.Bytes(), &res); err != nil || len(res.Calls) != 1 {
			t.Fatal(err, out.String())
		}
		return res
	}
	if got := run(`{"action":"close","agents":["alpha","INVALID"]}`); got.Calls[0].Status == "success" {
		t.Fatal(got)
	}
	if got := run(`{"action":"close","agent":"alpha","agents":["alpha"]}`); got.Calls[0].Status == "success" {
		t.Fatal(got)
	}
	var mixed struct {
		OK     bool
		Result string
	}
	got := run(`{"action":"close","agents":["beta","ghost","alpha","beta"]}`)
	if err := json.Unmarshal([]byte(got.Final), &mixed); err != nil || !mixed.OK || mixed.Result != "Closed beta.\nNo open subagent is named \"ghost\".\nClosed alpha.\nOpen subagents: gamma.\nA later message to a closed name starts a new one." {
		t.Fatal(got, err)
	}
	got = run(`{"action":"close","agents":["alpha","beta"]}`)
	var none struct {
		OK   bool
		Code string `json:"error_code"`
	}
	if err := json.Unmarshal([]byte(got.Final), &none); err != nil || none.OK || none.Code != "child_unavailable" {
		t.Fatal(got, err)
	}
	for _, name := range []string{"alpha", "beta"} {
		if _, err := session.Inspect(storage, repo, id+"/"+name, 1); err != nil {
			t.Fatal(err)
		}
	}
}

func TestAskResumesUndeliveredChildReport(t *testing.T) {
	for _, atApproval := range []bool{false, true} {
		name := "finished"
		if atApproval {
			name = "approval"
		}
		t.Run(name, func(t *testing.T) { testAskReportRecovery(t, atApproval) })
	}
}

func testAskReportRecovery(t *testing.T, atApproval bool) {
	repo, storage := t.TempDir(), t.TempDir()
	if err := os.Mkdir(filepath.Join(repo, ".git"), 0700); err != nil {
		t.Fatal(err)
	}
	if atApproval {
		config := filepath.Join(storage, "agents", "writer")
		if err := os.MkdirAll(config, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(config, "profile.json"), []byte(`{"description":"Write the result","permission_mode":"ask","tools":["write_file"],"model":"child-model"}`), 0600); err != nil {
			t.Fatal(err)
		}
	}
	parent, err := session.Open(storage, repo, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := parent.Rename("Recovery test"); err != nil {
		t.Fatal(err)
	}
	id, path := parent.ID(), parent.TranscriptPath()
	if err := parent.Close(); err != nil {
		t.Fatal(err)
	}
	invoke := func(prompt string, crash bool) (askResult, error) {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestAskProcess$", "--", "ask", "--json", "--resume", id, prompt)
		cmd.Dir = repo
		cmd.Env = append(os.Environ(), "GX_ASK_CHILD=1", "GX_TEST_DELEGATE=1", "GX_HOME="+storage, "GX_MODEL=fixture", "GX_BASE_URL=http://fixture", "GX_PROVIDER=chat", "GX_MODE=auto")
		if crash && atApproval {
			cmd.Env = append(cmd.Env, "GX_TEST_APPROVAL_DECISION=crash")
		} else if crash {
			cmd.Env = append(cmd.Env, "GX_TEST_EXIT_AFTER_REPORT="+path)
		}
		var diag bytes.Buffer
		cmd.Stderr = &diag
		out, err := cmd.Output()
		var res askResult
		if err != nil {
			t.Log(diag.String())
			return res, err
		}
		if err = json.Unmarshal(out, &res); err != nil {
			t.Fatal(err, string(out))
		}
		return res, nil
	}
	prompt, code := "Delegate fresh", 73
	if atApproval {
		prompt, code = "Review approval", 74
	}
	if _, err := invoke(prompt, true); err == nil {
		t.Fatal("parent unexpectedly exited normally")
	} else if e, ok := err.(*exec.ExitError); !ok || e.ExitCode() != code {
		t.Fatal(err)
	}
	const wait = `Batch {"action":"wait"}`
	first, err := invoke(wait, false)
	if atApproval {
		if err != nil || !strings.Contains(first.Final, "delegate interrupted: gx stopped before it finished.") || !strings.Contains(first.Final, "1 unread parent message") {
			t.Fatal(first, err)
		}
		if _, err := os.Stat(filepath.Join(repo, "result.txt")); !os.IsNotExist(err) {
			t.Fatal("unexpected write", err)
		}
	} else if err != nil || first.Final != "Parent received fresh conversation" {
		t.Fatal(first, err)
	}
	second, err := invoke(wait, false)
	if err != nil || !strings.Contains(second.Final, "No subagent is working") {
		t.Fatal(second, err)
	}
}

func TestTerminalDelegation(t *testing.T) {
	repo, storage := t.TempDir(), t.TempDir()
	if err := os.Mkdir(filepath.Join(repo, ".git"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "sample.txt"), []byte("file evidence"), 0600); err != nil {
		t.Fatal(err)
	}
	config := filepath.Join(storage, "agents", "writer")
	if err := os.MkdirAll(config, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(config, "profile.json"), []byte(`{"description":"Write the result","permission_mode":"ask","tools":["write_file"],"model":"child-model"}`), 0600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		message, want string
		resume, steer bool
	}{
		{"Delegate first", "Parent received child one", false, false},
		{"Delegate second", "Parent received child two", true, false},
		{"", "Parent received saved report", true, false},
		{"Delegate hold", "Parent received Finished waiting.", false, true},
		{"Delegate background", "Parent received Finished waiting.", false, false},
		{"Review approval", "Parent received ", false, false},
		{"Delegate switch-new", "Destination answered.", false, false},
		{"Delegate switch-resume", "Destination answered.", false, false},
		{"Delegate switch-fork", "Destination answered.", false, false},
	} {
		ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
		args := []string{"-test.run=^TestAskProcess$", "--"}
		if tc.resume {
			args = append(args, "-c")
		}
		if tc.message == "" {
			parent, err := session.Open(storage, repo, true)
			if err != nil {
				cancel()
				t.Fatal(err)
			}
			task := session.ChildTask{Agent: "reviewer", WorkID: "saved"}
			_, err = parent.SaveChildReport(task, task.Report("completed", "saved report"))
			closeErr := parent.Close()
			if err != nil || closeErr != nil {
				cancel()
				t.Fatal(err, closeErr)
			}
		} else {
			args = append(args, tc.message)
		}
		cmd := exec.CommandContext(ctx, os.Args[0], args...)
		cmd.Dir = repo
		cmd.Env = append(os.Environ(), "GX_ASK_CHILD=1", "GX_TEST_DELEGATE=1", "GX_HOME="+storage, "GX_MODEL=fixture", "GX_BASE_URL=http://fixture", "GX_PROVIDER=chat", "GX_MODE=auto")
		if tc.message == "Review approval" {
			cmd.Env = append(cmd.Env, "GX_TEST_APPROVAL_DECISION=approve", "GX_MODE=ask")
		}
		if tc.steer {
			cmd.Env = append(cmd.Env, "GX_TEST_STEER_WAIT=1")
		}
		in, err := cmd.StdinPipe()
		if err != nil {
			cancel()
			t.Fatal(err)
		}
		out, err := cmd.StdoutPipe()
		if err != nil {
			cancel()
			t.Fatal(err)
		}
		var diag bytes.Buffer
		cmd.Stderr = &diag
		if err := cmd.Start(); err != nil {
			cancel()
			t.Fatal(err)
		}
		r := bufio.NewReader(out)
		var transcript strings.Builder
		switchCmd, sourceID := "", ""
		if suffix, ok := strings.CutPrefix(tc.message, "Delegate switch-"); ok {
			switchCmd = "/" + suffix
		}
		sent := false
		for {
			line, err := r.ReadString('\n')
			transcript.WriteString(line)
			if err != nil {
				cancel()
				cmd.Wait()
				t.Fatal(err, transcript.String(), diag.String())
			}
			if tc.message == "Review approval" && strings.Contains(line, "Target:") && strings.Contains(line, "result.txt") {
				if _, err = io.WriteString(in, "y\n"); err != nil {
					cancel()
					t.Fatal(err)
				}
			}
			if (tc.message == "Delegate background" || switchCmd != "") && !sent && strings.Contains(line, "Parent receipt.") {
				sourceID = waitForDelegateReceipt(t, ctx, storage, repo, tc.message)
				next := "New request while reviewer works"
				if switchCmd != "" {
					next = switchCmd
				}
				if _, err = io.WriteString(in, next+"\n"); err != nil {
					cancel()
					t.Fatal(err)
				}
				sent = true
			}
			if switchCmd != "" {
				switch {
				case strings.Contains(line, "Resume a session."), strings.Contains(line, "Fork before a prompt"):
					_, err = io.WriteString(in, "1\n")
				case strings.Contains(line, "Started a new session."), strings.Contains(line, "Forked before prompt"), strings.Contains(line, "* session resumed: "):
					_, err = io.WriteString(in, "After switching sessions\n")
				}
				if err != nil {
					cancel()
					t.Fatal(err)
				}
			}
			if tc.steer && !sent && strings.Contains(line, `"action":"wait"`) {
				if _, err = io.WriteString(in, "Status please\n"); err != nil {
					cancel()
					t.Fatal(err)
				}
				sent = true
			}
			if strings.Contains(line, tc.want) {
				break
			}
		}
		if _, err = r.ReadString('>'); err == nil {
			_, err = io.WriteString(in, "/quit\n")
		}
		in.Close()
		waitErr := cmd.Wait()
		cancel()
		if err != nil || waitErr != nil || tc.steer && !strings.Contains(transcript.String(), "I am waiting for the reviewer.") {
			t.Fatal(err, waitErr, transcript.String(), diag.String())
		}
		if switchCmd != "" {
			if !strings.Contains(transcript.String(), "Stopped 1 running subagent task.") {
				t.Fatal(transcript.String())
			}
			parent, err := session.OpenID(storage, repo, sourceID)
			if err != nil {
				t.Fatal(err)
			}
			work, err := parent.SavedChildWork("reviewer")
			pending := parent.HasPendingForegroundWork()
			closeErr := parent.Close()
			if err != nil || closeErr != nil || pending || work.Outcome != "cancelled" {
				t.Fatal(work, pending, err, closeErr)
			}
		}

	}
	data, err := os.ReadFile(filepath.Join(repo, "result.txt"))
	if err != nil || string(data) != "approved" {
		t.Fatal("child write", string(data), err)
	}
}

// The terminal streams the reply before it commits the turn. Exercise the
// interval after the receipt is durable and before the blocked child returns.
func waitForDelegateReceipt(t *testing.T, ctx context.Context, storage, repo, prompt string) string {
	t.Helper()
	for ctx.Err() == nil {
		page, err := session.SavedPage(storage, repo, true, 1, "")
		if err == nil && len(page.Sessions) > 0 {
			id := page.Sessions[0].ID
			d, err := session.Inspect(storage, repo, id, 1)
			if err == nil && len(d.History) == 1 && d.History[0].User.Text == prompt && d.History[0].Assistant != nil {
				return id
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal(ctx.Err())
	return ""
}
