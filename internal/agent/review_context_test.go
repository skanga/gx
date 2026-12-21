package agent

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"unicode/utf8"

	"gx/internal/model"
	"gx/internal/provider"
	"gx/internal/session"
	"gx/internal/workspace"
)

func TestBoundedRootReviewContext(t *testing.T) {
	turns := []string{"one", "two", "three", "four", "five"}
	want := "current_request: five\nfirst_root_user_request: one\nrecent_root_user_request: four\nrecent_root_user_request: three\nrecent_root_user_request: two\n"
	if got := rootReviewContext(session.ReviewHistory{Requests: turns}); got != want {
		t.Fatalf("%q", got)
	}
	want = "current_request: five\nrecent_root_user_request: four\nrecent_root_user_request: three\nrecent_root_user_request: two\nrecent_root_user_request: one\nomitted_proven_root_user_turns: 9\n"
	if got := rootReviewContext(session.ReviewHistory{Requests: turns, Omitted: 9}); got != want {
		t.Fatalf("%q", got)
	}
	if got := rootReviewContext(session.ReviewHistory{Omitted: 3}); got != "" {
		t.Fatal(got)
	}
	for i := range turns {
		turns[i] = "head" + strings.Repeat("界", 1500) + "tail\nrole: other"
	}
	got := rootReviewContext(session.ReviewHistory{Requests: turns})
	if len(got) > 1024 || !utf8.ValidString(got) || strings.Count(got, "head") != 3 || strings.Count(got, `tail\x0arole: other`) != 3 || !strings.HasSuffix(got, "omitted_proven_root_user_turns: 2\n") {
		t.Fatalf("%q", got)
	}
}

func TestReviewerWireHistory(t *testing.T) {
	t.Setenv("VERCEL_OIDC_TOKEN", "")
	t.Setenv("AI_GATEWAY_API_KEY", "fixture")
	t.Setenv("GX_GATEWAY_BASE_URL", "http://127.0.0.1:4321")
	t.Setenv("GX_DISABLE_KEYCHAIN", "1")
	for _, protocol := range []string{"gateway", "codex", "google", "chat"} {
		t.Run(protocol, func(t *testing.T) {
			t.Setenv("GX_HOME", t.TempDir())
			a, _ := newTestAgent(t, "auto")
			call := model.Call{ID: "pending", Name: "shell", Arguments: `{"command":"go test"}`}
			for _, msg := range []model.Message{
				{Role: "user", Content: "Test the package", Images: []model.Image{{Name: "private-image"}}},
				{Role: "steering", ApprovalFeedbackFor: "earlier", Content: "private-approval-note"},
				{Role: "assistant", Content: "private-assistant-text", Calls: []model.Call{call, {ID: "sibling", Name: "private-sibling-call", Arguments: "{}"}}},
			} {
				if err := a.Session.Append(msg); err != nil {
					t.Fatal(err)
				}
			}
			action, err := a.Workspace.Prepare(context.Background(), call)
			if err != nil {
				t.Fatal(err)
			}
			seen := false
			a.Provider = &provider.Client{Protocol: protocol, Model: "coding", APIKey: "fixture", BaseURL: "http://127.0.0.1:4321", HTTP: &http.Client{Transport: searchGatewayTransport(func(r *http.Request) (*http.Response, error) {
				seen = true
				raw, err := io.ReadAll(r.Body)
				if err != nil {
					return nil, err
				}
				var body map[string]any
				if err := json.Unmarshal(raw, &body); err != nil {
					return nil, err
				}
				for _, forbidden := range []string{"private-approval-note", "private-image", "private-assistant-text", "private-sibling-call"} {
					if strings.Contains(string(raw), forbidden) {
						t.Errorf("leaked %s", forbidden)
					}
				}
				contextMsg := "review_context_kind: contextual\ntrusted_root_context:\ncurrent_request: Test the package\n"
				text, _ := json.Marshal(contextMsg)
				if !strings.Contains(string(raw), string(text)) || !strings.Contains(string(raw), "target_tool_call_id") {
					t.Error("missing review context or evidence")
				}
				waiting := "Tool call has not executed; it is pending permission review."
				switch protocol {
				case "gateway":
					p := body["prompt"].([]any)
					if len(p) != 4 || p[2].(map[string]any)["role"] != "assistant" || p[3].(map[string]any)["role"] != "tool" {
						t.Fatal(p)
					}
					part := p[2].(map[string]any)["content"].([]any)[0].(map[string]any)
					if part["toolCallId"] != "pending" || part["toolName"] != "shell" || part["input"].(map[string]any)["command"] != "go test" {
						t.Fatal(part)
					}
				case "codex", "google":
					items := body["input"].([]any)
					if len(items) != 4 {
						t.Fatal(items)
					}
					pending := items[2].(map[string]any)
					result := items[3].(map[string]any)
					if pending["type"] != "function_call" || pending["name"] != "shell" || result["call_id"] != "pending" {
						t.Fatal(items)
					}
					if protocol == "google" && items[1].(map[string]any)["signature"] != "skip_thought_signature_validator" {
						t.Fatal(items)
					}
				case "chat":
					if len(body["messages"].([]any)) != 2 || body["tool_choice"] != "required" || body["max_tokens"] != float64(2048) {
						t.Error("unexpected chat review")
					}
				}
				if strings.Contains(string(raw), waiting) != (protocol != "chat") {
					t.Error("unexpected pending result")
				}
				return &http.Response{StatusCode: 403, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(""))}, nil
			})}}
			allow, _, err := a.review(context.Background(), action)
			if !seen || allow || err == nil {
				t.Fatal(seen, allow, err)
			}
		})
	}
}

func TestReviewViewsKeepRootRequestsOutOfOrdinaryFileReviews(t *testing.T) {
	a, _ := newTestAgent(t, "auto")
	for _, m := range []model.Message{{Role: "user", Content: "Root request"}, {Role: "user", ChildMail: true, Content: "Private child report"}, {Role: "user", RuntimeNote: true, Content: "Runtime note"}} {
		if err := a.Session.Append(m); err != nil {
			t.Fatal(err)
		}
	}
	call := model.Call{ID: "write", Name: "write_file", Arguments: `{"path":"note","content":"ok"}`}
	for _, delegated := range []bool{false, true} {
		packet := &reviewPacket{Request: "untrusted child task", Call: call}
		h, err := a.reviewHistory(context.Background(), packet, call, &provider.Client{Protocol: "chat"}, false, false, delegated)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(h[0].Content, "untrusted child task") || strings.Contains(h[0].Content, "Root request") || strings.Contains(h[1].Content, "Private child report") || strings.Contains(h[1].Content, "Runtime note") {
			t.Fatal("unrelated text reached review")
		}
		want := "review_context_kind: normal\n"
		if delegated {
			want = "review_context_kind: contextual\ntrusted_root_context:\ncurrent_request: Root request\n"
		}
		if len(h) != 2 || h[1].Content != want || strings.Contains(packet.Request, "Root request") != delegated {
			t.Fatal(h[1].Content, packet.Request)
		}
	}
}

func TestDelegatedReviewTakesEvidenceFromChildAndRequestsFromRoot(t *testing.T) {
	t.Setenv("TYPESAFE_API_KEY", "fixture")
	t.Setenv("TYPESAFE_BASE_URL", "http://example.test/evaluate")
	root, _ := newTestAgent(t, "auto")
	child, _ := newTestAgent(t, "auto")
	call := model.Call{ID: "shared", Name: "shell", Arguments: `{"command":"go test"}`}
	for _, tc := range []struct {
		agent           *Agent
		request, result string
	}{
		{root, "root human request", "unrelated parent result"},
		{child, "parent-assigned task", "child evidence"},
	} {
		for _, m := range []model.Message{
			{Role: "user", Content: tc.request}, {Role: "assistant", Calls: []model.Call{{ID: "read", Name: "read_file", Arguments: "{}"}}},
			{Role: "tool", ToolCallID: "read", Content: tc.result}, {Role: "assistant", Calls: []model.Call{call}},
		} {
			if err := tc.agent.Session.Append(m); err != nil {
				t.Fatal(err)
			}
		}
	}
	action, err := child.Workspace.Prepare(context.Background(), call)
	if err != nil {
		t.Fatal(err)
	}
	root.Workspace.ReviewModel = "typesafeai/jev"
	root.Provider = &provider.Client{Protocol: "gateway", HTTP: &http.Client{Transport: searchGatewayTransport(func(r *http.Request) (*http.Response, error) {
		var packet struct{ State map[string]string }
		if err := json.NewDecoder(r.Body).Decode(&packet); err != nil {
			return nil, err
		}
		policy := packet.State["review_policy"]
		if !strings.Contains(policy, "child evidence") || !strings.Contains(policy, "review_origin: subagent") || strings.Contains(policy, "unrelated parent result") || strings.Contains(policy, "parent-assigned task") {
			t.Error(policy)
		}
		if got := packet.State["review_context"]; got != "review_context_kind: contextual\ntrusted_root_context:\ncurrent_request: root human request\n" {
			t.Error(got)
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"answers":{"decision":{"choice":"clear"}}}`))}, nil
	})}}
	ctx := context.WithValue(context.Background(), delegatedReviewKey{}, reviewOrigin{session: child.Session})
	allow, _, err := root.review(ctx, action)
	if !allow || err != nil {
		t.Fatal(allow, err)
	}
}

func TestRootReviewReservesDetachedFeedback(t *testing.T) {
	long := strings.Repeat("x", 2000)
	h := session.ReviewHistory{Requests: []string{"first" + long, "recent" + long, "current" + long}, PastFeedback: []string{"private" + long}, CurrentFeedback: []string{"private" + long}}
	for _, want := range []int{1024 - 320 - 384, 1024 - 320, 1024} {
		got := rootReviewContext(h)
		if len(got) != want || strings.Contains(got, "private") || strings.Contains(got, "permission_feedback") ||
			!strings.Contains(got, "first_root_user_request: first") || !strings.Contains(got, "recent_root_user_request: recent") || !strings.Contains(got, "current_request: current") {
			t.Fatalf("want %d bytes, got %d: %s", want, len(got), got)
		}
		if h.CurrentFeedback != nil {
			h.CurrentFeedback = nil
		} else {
			h.PastFeedback = nil
		}
	}
	h.PastFeedback = []string{"old", "older", long}
	h.CurrentFeedback = []string{"old", "older", long}
	got := rootReviewContext(h)
	want := 1024 - (320 - 64) - (384 - 64) - len("omitted_trusted_user_permission_feedback: 4\n")
	if len(got) != want {
		t.Fatalf("merged count: got %d, want %d", len(got), want)
	}
}

func TestShellReviewUsesPreparedAction(t *testing.T) {
	a, _ := newTestAgent(t, "auto")
	if err := a.Session.Append(model.Message{Role: "user", Content: "private request"}); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name       string
		packet     reviewPacket
		contextual bool
	}{
		{"stop", reviewPacket{}, false},
		{"poll", reviewPacket{}, false},
		{"run", reviewPacket{Shell: &workspace.ShellRun{Action: "run", Command: "pwd"}}, true},
		{"input", reviewPacket{Receiver: &workspace.ShellReceiver{SessionID: "job"}}, true},
	} {
		call := model.Call{ID: tc.name, Name: "shell", Arguments: `{"action":"stop","session_id":"job"}`}
		switch tc.name {
		case "poll":
			call.Arguments = `{"action":"interact","session_id":"job"}`
		case "run":
			call.Arguments = `{"command":"pwd"}`
		case "input":
			call.Arguments = `{"action":"interact","session_id":"job","chars":"x"}`
		}
		tc.packet.Call = call
		h, err := a.reviewHistory(context.Background(), &tc.packet, call, &provider.Client{Protocol: "chat"}, false, false, false)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(h[1].Content, "private request") != tc.contextual {
			t.Error(tc.name, h[1].Content)
		}
	}
}

func TestNestedReportReviewDoesNotInheritHumanRequest(t *testing.T) {
	root, _ := newTestAgent(t, "auto")
	worker, _ := newTestAgent(t, "auto")
	worker.parentAgent = root
	if err := root.Session.Append(model.Message{Role: "user", Content: "main request"}); err != nil {
		t.Fatal(err)
	}
	for _, m := range []model.Message{
		{Role: "user", Content: "parent task", ParentAuthored: true},
		{Role: "assistant", Content: "done"},
		{Role: "user", Content: "helper report", ChildMail: true},
		{Role: "assistant", Content: "checking"},
	} {
		if err := worker.Session.Append(m); err != nil {
			t.Fatal(err)
		}
	}
	call := model.Call{ID: "check", Name: "shell", Arguments: `{"command":"go test"}`}
	for _, reviewer := range []*Agent{worker, root} {
		ctx := context.Background()
		if reviewer == root {
			ctx = context.WithValue(ctx, delegatedReviewKey{}, reviewOrigin{session: worker.Session})
		}
		for _, client := range []*provider.Client{nil, {Protocol: "chat"}} {
			packet := &reviewPacket{Request: "old user request", Call: call}
			history, err := reviewer.reviewHistory(ctx, packet, call, client, false, false, true)
			if err != nil {
				t.Fatal(err)
			}
			if packet.Request != "" || strings.Contains(history[1].Content, "old user request") || (client != nil && history[1].Content != "review_context_kind: normal\n") {
				t.Fatalf("unexpected review context: %q", history[1].Content)
			}
		}
	}
}
