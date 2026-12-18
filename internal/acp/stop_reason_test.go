package acp

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"gx/internal/profile"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"gx/internal/agent"
	"gx/internal/model"
	"gx/internal/session"
	"gx/internal/workspace"
)

type editorSteps struct {
	remaining    int
	cut          bool
	history      []model.Message
	requests     int
	failure      error
	failuresLeft int
	usage        *model.Usage
}

func (p *editorSteps) Turn(_ context.Context, history []model.Message, _ []model.Tool, _ func(string)) (model.Message, error) {
	p.history = history
	p.requests++
	if p.remaining > 0 {
		p.remaining--
		if p.cut {
			return model.Message{Role: "assistant", Content: "partial reply", OutputCut: &model.OutputCut{}}, model.ErrOutputLimit
		}
		return model.Message{Role: "assistant", Usage: p.usage, Calls: []model.Call{{ID: fmt.Sprintf("step_%d", p.requests), Name: "read_file", Arguments: `{"path":"go.mod"}`}}}, nil
	}
	if p.failuresLeft > 0 {
		p.failuresLeft--
		return model.Message{}, p.failure
	}
	return model.Message{Role: "assistant", Content: "done", Usage: p.usage}, nil
}

func TestEditorTurnLimits(t *testing.T) {
	for _, tc := range []struct {
		name        string
		steps       uint64
		beforeFinal int
		cut         bool
		want        string
	}{
		{"one tool", 1, 1, false, "max_turn_requests"}, {"two tools", 2, 2, false, "max_turn_requests"},
		{"last step finishes", 2, 1, false, "end_turn"}, {"three truncated replies", 0, 3, true, "max_tokens"},
		{"truncated at step limit", 1, 1, true, "max_tokens"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			storage := t.TempDir()
			t.Setenv(profile.StepEnv, strconv.FormatUint(tc.steps, 10))
			if err := os.WriteFile(filepath.Join(root, "go.mod"), []byte("module editorfixture"), 0600); err != nil {
				t.Fatal(err)
			}
			w, err := workspace.OpenConfigured(root, "", storage, root, profile.DirectoryLaunch{})
			if err != nil {
				t.Fatal(err)
			}
			if w.MaxAgentSteps != tc.steps {
				t.Fatal("step limit not loaded")
			}
			ss, err := session.Open(t.TempDir(), root, false)
			if err != nil {
				t.Fatal(err)
			}
			defer ss.Close()
			p := editorSteps{remaining: tc.beforeFinal, cut: tc.cut}
			native := tc.steps == 1
			var wire bytes.Buffer
			s := server{initialized: true, notices: native, out: json.NewEncoder(&wire), active: &active{a: &agent.Agent{Provider: &p, Session: ss, Workspace: w, Mode: "full-access"}}}
			prompt := func(text string) string {
				t.Helper()
				reason, issue := editorTestPrompt(t, &s, &wire, text)
				if issue != nil {
					t.Fatal(issue)
				}
				return reason.StopReason
			}
			if got := prompt("First prompt"); got != tc.want {
				t.Fatalf("first stop: %s", got)
			}
			messages := ss.Messages()
			summary := messages[len(messages)-1].TurnSummary
			if summary == nil || summary.Failed != (tc.want != "end_turn") {
				t.Fatalf("stop %q saved summary %+v", tc.want, summary)
			}
			switch tc.want {
			case "max_turn_requests":
				checkFailureText(t, wire.Bytes(), agent.ErrStepLimit.Error())
			case "max_tokens":
				times := ""
				if tc.beforeFinal > 1 {
					times = " 3 times in a row"
				}
				checkFailureText(t, wire.Bytes(), "The reply reached its output limit"+times+" before it was complete, so gx stopped the turn. Continue with a follow-up prompt if needed.")
				if bytes.Contains(wire.Bytes(), []byte(`"severity":"warning"`)) != native || bytes.Count(wire.Bytes(), []byte("partial reply")) != tc.beforeFinal {
					t.Fatal(wire.String())
				}
				if bytes.Count(wire.Bytes(), []byte("Asking the model to continue from where it stopped.")) != tc.beforeFinal-1 || !bytes.Contains(wire.Bytes(), []byte("The response hit the provider's length limit")) {
					t.Fatal(wire.String())
				}
			}
			if got := prompt("Continue."); got != "end_turn" {
				t.Fatalf("continuation: %s", got)
			}
			history, err := json.Marshal(p.history)
			if err != nil {
				t.Fatal(err)
			}
			for _, want := range []string{"First prompt", "Continue."} {
				if !strings.Contains(string(history), want) {
					t.Fatal("missing", want)
				}
			}
			if !tc.cut {
				if !strings.Contains(string(history), "module editorfixture") {
					t.Fatal("missing tool result")
				}
				for i := 1; i <= tc.beforeFinal; i++ {
					id := fmt.Sprintf("step_%d", i)
					if !strings.Contains(string(history), id) {
						t.Fatal("missing tool step", id)
					}
				}
			}
		})
	}
}

func checkFailureText(t *testing.T, wire []byte, want string) {
	t.Helper()
	for _, line := range bytes.Split(bytes.TrimSpace(wire), []byte("\n")) {
		var event struct {
			Params struct {
				Update struct {
					SessionUpdate, MessageID string
					Content                  json.RawMessage
				}
			}
		}
		if err := json.Unmarshal(line, &event); err != nil {
			t.Fatal(err)
		}
		u := event.Params.Update
		if u.SessionUpdate != "agent_message_chunk" {
			continue
		}
		var content struct{ Text string }
		if json.Unmarshal(u.Content, &content) == nil && content.Text == want && u.MessageID != "" {
			return
		}
	}
	t.Fatalf("missing message with ID for %q", want)
}

type editorTestResult struct {
	StopReason string
	Usage      map[string]int64
}

func editorTestPrompt(t *testing.T, s *server, wire *bytes.Buffer, text string) (editorTestResult, *rpcError) {
	t.Helper()
	wire.Reset()
	raw, err := json.Marshal(object{"sessionId": s.active.a.Session.ID(), "prompt": []object{{"type": "text", "text": text}}})
	if err != nil {
		t.Fatal(err)
	}
	_, issue := s.dispatch(context.Background(), packet{ID: json.RawMessage("1"), Method: "session/prompt", Params: raw})
	if issue != nil {
		t.Fatal(issue)
	}
	s.workers.Wait()
	var reply struct {
		Result editorTestResult
		Error  *rpcError
	}
	lines := bytes.Split(bytes.TrimSpace(wire.Bytes()), []byte("\n"))
	if err := json.Unmarshal(lines[len(lines)-1], &reply); err != nil {
		t.Fatal(string(wire.Bytes()), err)
	}
	return reply.Result, reply.Error
}

type refusedRequest struct{}

func (refusedRequest) Error() string       { return "provider returned HTTP 400" }
func (refusedRequest) FailureKind() string { return "invalid_request" }

func TestEditorProviderFailureHistory(t *testing.T) {
	block := &model.RetryFailure{Cause: "content_filter", Label: "content filtered", Err: fmt.Errorf("content filtered")}
	for _, tc := range []struct {
		name            string
		steps, failures int
		failure         error
		reason          string
		rpcErr          bool
	}{
		{"rejected request", 0, 1, refusedRequest{}, "refusal", false},
		{"unknown image capability", 0, 1, model.ImageCapabilityUnavailable, "", true},
		{"text-only model", 0, 1, model.NativeImageUnavailable, "", true},
		{"rejected stream", 0, 1, fmt.Errorf("invalid stream"), "", true},
		{"content filter", 0, 4, block, "refusal", false},
		{"rejected after tool", 1, 1, refusedRequest{}, "end_turn", false},
		{"content filter after tool", 1, 4, block, "end_turn", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, storage := t.TempDir(), t.TempDir()
			w, err := workspace.Open(root, "")
			if err != nil {
				t.Fatal(err)
			}
			ss, err := session.Open(storage, root, false)
			if err != nil {
				t.Fatal(err)
			}
			id := ss.ID()
			p := editorSteps{}
			var wire bytes.Buffer
			v := &active{a: &agent.Agent{Provider: &p, Session: ss, Workspace: w, Mode: "full-access"}}
			s := server{initialized: true, out: json.NewEncoder(&wire), active: v}
			defer s.releaseSession()
			if got, issue := editorTestPrompt(t, &s, &wire, "Earlier successful turn"); got.StopReason != "end_turn" || issue != nil {
				t.Fatal(got, issue)
			}
			p.remaining, p.failure, p.failuresLeft = tc.steps, tc.failure, tc.failures
			s.notices = true
			got, issue := editorTestPrompt(t, &s, &wire, "Prompt that failed")
			if got.StopReason != tc.reason || (issue != nil) != tc.rpcErr || p.failuresLeft != 0 {
				t.Fatal(got, issue, p.failuresLeft)
			}
			if tc.failure == block {
				checkFailureText(t, wire.Bytes(), "Blocked by the content filter. Change your request and send it again.")
			}
			if _, ok := tc.failure.(model.ImagePromptError); ok && *issue != (rpcError{-32602, "Image prompts are unavailable for the selected model"}) {
				t.Fatalf("image failure returned %+v", issue)
			}
			if err := ss.Close(); err != nil {
				t.Fatal(err)
			}
			ss, err = session.OpenWorkspaceID(storage, root, id)
			if err != nil {
				t.Fatal(err)
			}
			v.a.Session = ss
			wire.Reset()
			if err := s.replay(ss); err != nil {
				t.Fatal(err)
			}
			check := func(data string) {
				t.Helper()
				if !strings.Contains(data, "Earlier successful turn") || strings.Contains(data, "Prompt that failed") != (tc.steps > 0) {
					t.Fatal(data)
				}
			}
			check(wire.String())
			wire.Reset()
			if got, issue := editorTestPrompt(t, &s, &wire, "Continue after reload"); got.StopReason != "end_turn" || issue != nil {
				t.Fatal(got, issue)
			}
			data, err := json.Marshal(p.history)
			if err != nil {
				t.Fatal(err)
			}
			check(string(data))
		})
	}
}

func (*editorSteps) ContextWindow() uint32 { return 128000 }
func TestEditorPromptUsage(t *testing.T) {
	root := t.TempDir()
	w, err := workspace.Open(root, "")
	if err != nil {
		t.Fatal(err)
	}
	ss, err := session.Open(t.TempDir(), root, false)
	if err != nil {
		t.Fatal(err)
	}
	defer ss.Close()
	input, output, reasoning, cached := int64(7), int64(3), int64(2), int64(0)
	p := editorSteps{remaining: 1, usage: &model.Usage{Input: &input, Output: &output, Reasoning: &reasoning, CacheRead: &cached}}
	var wire bytes.Buffer
	s := server{initialized: true, out: json.NewEncoder(&wire), active: &active{a: &agent.Agent{Session: ss, Workspace: w, Provider: &p, Mode: "full-access"}}}
	result, issue := editorTestPrompt(t, &s, &wire, "Count the tokens.")
	want := map[string]int64{"inputTokens": 14, "outputTokens": 6, "reasoningTokens": 4, "cacheReadTokens": 0}
	if issue != nil || !maps.Equal(result.Usage, want) {
		t.Fatal(result, issue)
	}
	if !strings.Contains(wire.String(), `"sessionUpdate":"usage_update","size":128000,"used":10`) {
		t.Fatal(wire.String())
	}
	p.usage = nil
	result, issue = editorTestPrompt(t, &s, &wire, "Unmeasured.")
	if issue != nil || result.Usage == nil || len(result.Usage) != 0 || strings.Contains(wire.String(), "usage_update") {
		t.Fatal(result, issue, wire.String())
	}
}

type compactEditorProvider struct {
	editorSteps
	waiting chan struct{}
}

func (p *compactEditorProvider) Turn(ctx context.Context, history []model.Message, tools []model.Tool, emit func(string)) (model.Message, error) {
	reply, err := p.editorSteps.Turn(ctx, history, tools, emit)
	if len(history) > 0 && strings.Contains(history[0].Content, "archived conversation") {
		if p.waiting != nil {
			close(p.waiting)
			<-ctx.Done()
			return model.Message{}, ctx.Err()
		}
		reply.Content = "Retain the build decision."
	}
	return reply, err
}

func TestEditorManualCompact(t *testing.T) {
	root := t.TempDir()
	w, err := workspace.Open(root, "")
	if err != nil {
		t.Fatal(err)
	}
	storage := t.TempDir()
	ss, err := session.Open(storage, root, false)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { ss.Close() }()
	count := int64(42)
	p := compactEditorProvider{editorSteps: editorSteps{usage: &model.Usage{Input: &count, Output: &count}}}
	var wire bytes.Buffer
	s := server{initialized: true, out: json.NewEncoder(&wire), active: &active{a: &agent.Agent{Provider: &p, Session: ss, Workspace: w, Mode: "full-access"}}}
	for i, ask := range []string{"first question", "second question"} {
		_, issue := editorTestPrompt(t, &s, &wire, "/compact")
		if issue == nil || *issue != (rpcError{-32600, "No context to compact."}) || p.requests != i {
			t.Fatal(i, issue, p.requests)
		}
		if _, issue = editorTestPrompt(t, &s, &wire, ask); issue != nil {
			t.Fatal(issue)
		}
	}
	before := ss.ContextMessages()
	p.failure, p.failuresLeft = refusedRequest{}, 1
	if _, issue := editorTestPrompt(t, &s, &wire, "/compact"); issue == nil || *issue != (rpcError{-32603, "Compaction failed. Try /compact again."}) {
		t.Fatal(issue)
	}
	p.waiting = make(chan struct{})
	params := func(text string) json.RawMessage {
		raw, err := json.Marshal(object{"sessionId": ss.ID(), "prompt": []object{{"type": "text", "text": text}}})
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	wire.Reset()
	s.dispatch(context.Background(), packet{ID: json.RawMessage("1"), Method: "session/prompt", Params: params("/compact")})
	select {
	case <-p.waiting:
	case <-time.After(5 * time.Second):
		t.Fatal("summary request did not arrive")
	}
	if _, issue := s.dispatch(context.Background(), packet{Method: "session/prompt", Params: params("continue")}); issue == nil || issue.Message != "Prompt already in progress" {
		t.Fatal(issue)
	}
	s.dispatch(context.Background(), packet{Method: "session/cancel", Params: params("")})
	s.workers.Wait()
	if !strings.Contains(wire.String(), `"stopReason":"cancelled"`) {
		t.Fatal(wire.String())
	}
	p.waiting = nil
	if got := ss.ContextMessages(); !reflect.DeepEqual(got, before) {
		t.Fatal("cancelled or failed summary changed context", got)
	}

	result, issue := editorTestPrompt(t, &s, &wire, " /compact ")
	if issue != nil || result.StopReason != "end_turn" || result.Usage["inputTokens"] != 42 {
		t.Fatal(result, issue)
	}
	if messages := ss.Messages(); len(messages) != len(before) {
		t.Fatal(messages)
	}
	id := ss.ID()
	if err := ss.Close(); err != nil {
		t.Fatal(err)
	}
	ss, err = session.OpenWorkspaceID(storage, root, id)
	if err != nil {
		t.Fatal(err)
	}
	s.active.a.Session = ss
	wire.Reset()
	if err := s.replay(ss); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(wire.String(), "first question") || strings.Contains(wire.String(), "Retain the build decision.") || strings.Contains(wire.String(), "/compact") {
		t.Fatal(wire.String())
	}
	if _, issue = editorTestPrompt(t, &s, &wire, "continue"); issue != nil {
		t.Fatal(issue)
	}
	data, _ := json.Marshal(p.history)
	if strings.Contains(string(data), "/compact") || !strings.Contains(string(data), "second question") || !strings.Contains(string(data), "Retain the build decision.") {
		t.Fatal(string(data))
	}
}
