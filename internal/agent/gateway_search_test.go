package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"gx/internal/model"
	"gx/internal/profile"
	"gx/internal/provider"
	"gx/internal/session"
)

type searchGatewayTransport func(*http.Request) (*http.Response, error)

func (f searchGatewayTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestGatewayFirstCallToolChoice(t *testing.T) {
	t.Setenv("GX_GATEWAY_BASE_URL", "http://localhost:8765")
	t.Setenv("AI_GATEWAY_API_KEY", "fixture")
	t.Setenv("VERCEL_OIDC_TOKEN", "")
	a, storage := newTestAgent(t, "auto")
	a.Profile = storage
	off := false
	if _, err := profile.SetJSONBoolSetting(storage, profile.SessionTitles, &off); err != nil {
		t.Fatal(err)
	}
	a.Workspace.FirstToolChoice = "none"
	var choices []string
	a.Provider = &provider.Client{Protocol: "gateway", Model: "fixture", HTTP: &http.Client{Transport: searchGatewayTransport(func(r *http.Request) (*http.Response, error) {
		var body struct{ ToolChoice struct{ Type string } }
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			return nil, err
		}
		choices = append(choices, body.ToolChoice.Type)
		frames := []string{`{"type":"text-delta","delta":"Done."}`, `{"type":"finish","finishReason":{"unified":"stop"}}`}
		if len(choices) == 1 {
			frames = []string{`{"type":"tool-call","toolCallId":"c1","toolName":"glob_files","input":{"pattern":"*.txt"}}`, `{"type":"finish","finishReason":{"unified":"tool-calls"}}`}
		}
		return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader("data: " + strings.Join(frames, "\n\ndata: ") + "\n\n"))}, nil
	})}}
	for _, prompt := range []string{"List text files.", "Thanks."} {
		if err := a.Run(context.Background(), prompt); err != nil {
			t.Fatal(err)
		}
	}
	if !slices.Equal(choices, []string{"none", "auto", "none"}) {
		t.Fatal(choices)
	}
}

func TestGatewayHostedSearchTurn(t *testing.T) {
	t.Setenv("GX_GATEWAY_BASE_URL", "http://localhost:8765")
	t.Setenv("AI_GATEWAY_API_KEY", "fixture")
	t.Setenv("VERCEL_OIDC_TOKEN", "")
	for _, tc := range []struct{ name, backend, action, tool string }{
		{"default", "", "", "exa_search"},
		{"parallel", "ai_gateway_parallel_search", "allow", "parallel_search"},
		{"perplexity", "ai_gateway_perplexity_search", "allow", "perplexity_search"},
		{"ask", "", "ask", ""}, {"deny", "", "deny", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("GX_WEB_SEARCH_BACKEND", tc.backend)
			a, storage := newTestAgent(t, "auto")
			a.Profile = storage
			if tc.action != "" {
				raw := fmt.Sprintf(`{"permission":{"web_search":{"*":%q}}}`, tc.action)
				if err := os.WriteFile(filepath.Join(storage, "settings.json"), []byte(raw), 0600); err != nil {
					t.Fatal(err)
				}
			}
			off := false
			if _, err := profile.SetJSONBoolSetting(storage, profile.SessionTitles, &off); err != nil {
				t.Fatal(err)
			}
			requests := 0
			a.Provider = &provider.Client{Protocol: "gateway", Model: "fixture", HTTP: &http.Client{Transport: searchGatewayTransport(func(r *http.Request) (*http.Response, error) {
				requests++
				var body struct {
					Prompt []json.RawMessage
					Tools  []struct{ Type, ID, Name, Description string }
				}
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					return nil, err
				}
				var name string
				var names []string
				for _, tool := range body.Tools {
					names = append(names, tool.Name)
					if tool.Name == "web_fetch" && !strings.Contains(tool.Description, "public http(s) URL the user named") {
						t.Errorf("unexpected fetch instructions %q", tool.Description)
					}
					if tool.Type == "provider" && tool.ID == "gateway."+tool.Name {
						name = tool.Name
					}
					if tool.Name == "web_search" {
						t.Error("advertised local search")
					}
				}
				wantNames := []string{"read_file", "glob_files", "grep_files", "edit_file", "write_file", "shell", "toolbox", "ask_user_question", "web_fetch"}
				if tc.tool != "" {
					wantNames = append(wantNames, tc.tool)
				}
				wantNames = append(wantNames, "read_tool_result")
				if !slices.Equal(names, wantNames) {
					t.Errorf("tools on request %d: got %v, want %v", requests, names, wantNames)
				}
				if name != tc.tool {
					t.Errorf("search tool %q, want %q", name, tc.tool)
				}
				prompt, _ := json.Marshal(body.Prompt)
				if n := strings.Count(string(prompt), "Use the web search tool for current public information"); (name == "" && n != 0) || (name != "" && n != 1) {
					t.Errorf("guidance count %d", n)
				}
				frames := []string{`{"type":"text-delta","delta":"Search handled."}`, `{"type":"finish","finishReason":{"unified":"stop"}}`}
				if requests == 1 && name != "" {
					frames = []string{fmt.Sprintf(`{"type":"tool-call","toolCallId":"s1","toolName":%q,"input":{"query":"current release"}}`, name),
						`{"type":"tool-result","toolCallId":"s1","result":{"results":[{"url":"https://example.com/release"}]}}`,
						`{"type":"finish","finishReason":{"unified":"tool-calls"}}`}
				} else if name != "" && !strings.Contains(string(prompt), "https://example.com/release") {
					t.Errorf("missing search result in synthesis request")
				}
				return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader("data: " + strings.Join(frames, "\n\ndata: ") + "\n\n"))}, nil
			})}}
			if err := a.Run(context.Background(), "Search public release information."); err != nil {
				t.Fatal(err)
			}
			want := 1
			if tc.tool != "" {
				want = 2
			}
			if requests != want || len(a.Session.Operations()) != 0 {
				t.Fatalf("%d requests, operations %v", requests, a.Session.Operations())
			}
			messages := a.Session.Messages()
			if messages[len(messages)-1].Content != "Search handled." {
				t.Fatal(messages)
			}
		})
	}
}

func TestProviderResentChildMessage(t *testing.T) {
	for _, protocol := range []string{"gateway", "codex", "chat", "google", "anthropic"} {
		t.Run(protocol+"/resume", func(t *testing.T) { testProviderResentChildMessage(t, protocol, false) })
		t.Run(protocol+"/within-turn compaction", func(t *testing.T) { testProviderResentChildMessage(t, protocol, true) })
	}
}

func testProviderResentChildMessage(t *testing.T, protocol string, compact bool) {
	t.Setenv("GX_GATEWAY_BASE_URL", "http://localhost:8765")
	t.Setenv("AI_GATEWAY_API_KEY", "fixture")
	t.Setenv("VERCEL_OIDC_TOKEN", "")
	a, store := newTestAgent(t, "full-access")
	a.Profile = store
	off := false
	if _, err := profile.SetJSONBoolSetting(store, profile.SessionTitles, &off); err != nil {
		t.Fatal(err)
	}
	var childTurns atomic.Int32
	a.ChildProvider = func(Provider, profile.AgentProfile) (Provider, string) {
		return turnFunc(func(context.Context, []model.Message, []model.Tool, func(string)) (model.Message, error) {
			childTurns.Add(1)
			return model.Message{Role: "assistant", Content: "Child finished."}, nil
		}), "fixture"
	}
	turns := 0
	var connection *profile.ModProvider
	if protocol == "anthropic" {
		connection = &profile.ModProvider{Name: "fixture", Protocol: "anthropic-messages", BaseURL: "http://localhost:8765"}
	}
	a.Provider = &provider.Client{Protocol: protocol, Connection: connection, BaseURL: "http://localhost:8765", APIKey: "fixture", Model: "fixture", HTTP: &http.Client{Transport: searchGatewayTransport(func(r *http.Request) (*http.Response, error) {
		if r.Method == http.MethodGet {
			return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`{"data":[{"id":"fixture"}]}`))}, nil
		}
		body, err := io.ReadAll(r.Body)
		if err != nil {
			return nil, err
		}
		turns++
		args := `{"action":"message","agent":"worker","message":"Read the notes","report":"never"}`
		frames := []string{`{"type":"text-delta","delta":"Done."}`, `{"type":"finish","finishReason":{"unified":"stop"}}`}
		idField := map[string]string{"gateway": "toolCallId", "codex": "call_id", "chat": "tool_call_id", "google": "call_id", "anthropic": "tool_use_id"}[protocol]
		wireID := fmt.Sprintf(`"%s":"delegate"`, idField)
		resend := turns == 1 || turns == 2 && compact || turns == 3 && !compact
		if resend {
			if turns != 1 {
				if compact && strings.Contains(string(body), wireID) {
					t.Error("checkpoint retained tool frames in the prompt")
				}
				args = `{"request":{"report":"never","message":"Read the notes","agent":"worker","action":"message"}}`
			}
			frames = []string{`{"type":"tool-call","toolName":"subagent","toolCallId":"delegate","input":` + args + `}`, `{"type":"finish","finishReason":{"unified":"tool-calls"}}`}
		} else if turns == 4 {
			count := strings.Count(string(body), wireID)
			if protocol == "chat" || protocol == "google" || protocol == "anthropic" {
				count += strings.Count(string(body), `"id":"delegate"`)
			}
			if count != 4 {
				t.Errorf("found %d call and result IDs, want 4", count)
			}
		}
		switch protocol {
		case "anthropic":
			block, finish := `{"type":"text","text":"Done."}`, "end_turn"
			if resend {
				block, finish = `{"type":"tool_use","id":"delegate","name":"subagent","input":`+args+`}`, "tool_use"
			}
			frames = []string{`{"type":"message_start","message":{}}`, `{"type":"content_block_start","index":0,"content_block":` + block + `}`, `{"type":"content_block_stop","index":0}`, `{"type":"message_delta","delta":{"stop_reason":"` + finish + `"}}`, `{"type":"message_stop"}`}
		case "google":
			frames = []string{`{"event_type":"interaction.created","interaction":{"id":"i"}}`}
			status := "completed"
			if resend {
				frames = append(frames, `{"event_type":"step.start","index":0,"step":{"type":"function_call","id":"delegate","name":"subagent","arguments":`+args+`}}`)
				status = "requires_action"
			} else {
				frames = append(frames, `{"event_type":"step.start","index":0,"step":{"type":"model_output"}}`, `{"event_type":"step.delta","index":0,"delta":{"type":"text","text":"Done."}}`)
			}
			frames = append(frames, `{"event_type":"step.stop","index":0}`, `{"event_type":"interaction.completed","interaction":{"id":"i","status":"`+status+`"}}`, "[DONE]")
		case "codex":
			output := `{"type":"message","content":[{"type":"output_text","text":"Done."}]}`
			if resend {
				frames = append(frames, `{"type":"response.output_item.added","output_index":0,"item":{"type":"function_call","call_id":"delegate","name":"subagent"}}`)
				output = fmt.Sprintf(`{"type":"function_call","call_id":"delegate","name":"subagent","arguments":%q}`, args)
			}
			frames = append(frames, `{"type":"response.completed","response":{"status":"completed","output":[`+output+`]}}`)
		case "chat":
			delta, finish := `{"content":"Done."}`, "stop"
			if resend {
				delta = fmt.Sprintf(`{"tool_calls":[{"index":0,"id":"delegate","function":{"name":"subagent","arguments":%q}}]}`, args)
				finish = "tool_calls"
			}
			frames = []string{`{"choices":[{"index":0,"delta":` + delta + `,"finish_reason":"` + finish + `"}]}`, "[DONE]"}
		}
		return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader("data: " + strings.Join(frames, "\n\ndata: ") + "\n\n"))}, nil
	})}}
	if compact {
		a.ToolEvent = func(c model.Call, target, status, text string, _ *session.EditSummary) {
			if c.ID == "delegate" && status == "completed" {
				err := a.Session.SaveCheckpoint(0, len(a.Session.Messages()), "Child received the task.", session.CompactionFollowUp{}, "")
				if err != nil {
					t.Fatal(err)
				}
			}
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := a.Run(ctx, "Delegate."); err != nil {
		t.Fatal(err)
	}
	if !compact {
		id := a.Session.ID()
		if err := a.Session.Close(); err != nil {
			t.Fatal(err)
		}
		var err error
		a.Session, err = session.OpenID(store, a.Workspace.Root, id)
		if err != nil {
			t.Fatal(err)
		}
		if err := a.Run(ctx, "Retry the call."); err != nil {
			t.Fatal(err)
		}
	}
	ops := a.Session.Operations()
	if !a.Session.SubagentStarted("delegate") {
		t.Fatal("the first message did not record that it started the child")
	}
	for _, op := range ops {
		if op.Call.GatewayRepeatOf == "delegate" && op.SubagentStarted {
			t.Fatal("the repeated message recorded a second start")
		}
	}
	wantTurns := 4
	if compact {
		wantTurns = 3
	}
	if turns != wantTurns || childTurns.Load() != 1 || len(ops) != 2 || ops[0].Call.ID == ops[1].Call.ID || ops[1].Call.GatewayRepeatOf != "delegate" || ops[1].Status != "completed" || !compact && !strings.Contains(ops[1].Result, "work on it has ended") {
		t.Fatalf("parent requests %d, child requests %d, operations %+v", turns, childTurns.Load(), ops)
	}
}

func TestDeniedBuiltinAdvertisementAndAdmission(t *testing.T) {
	a, storage := newTestAgent(t, "auto")
	a.Profile = storage
	if err := os.WriteFile(filepath.Join(storage, "settings.json"), []byte(`{"permission":{"read":"deny","grep_files":"deny"},"session_titles":false}`), 0600); err != nil {
		t.Fatal(err)
	}
	a.Provider = turnFunc(func(_ context.Context, history []model.Message, tools []model.Tool, _ func(string)) (model.Message, error) {
		for _, tool := range tools {
			if tool.Name == "read_file" || tool.Name == "grep_files" {
				t.Errorf("advertised denied tool %s", tool.Name)
			}
		}
		if history[len(history)-1].Role == "user" {
			return model.Message{Role: "assistant", Calls: []model.Call{
				toolCall("direct", "read_file", map[string]string{"path": "missing.txt"}),
				{ID: "carried", Name: "toolbox", Arguments: `{"run":"search","arguments":{"query":"needle"}}`},
			}}, nil
		}
		for _, id := range []string{"direct", "carried"} {
			if !slices.ContainsFunc(history, func(m model.Message) bool {
				return m.ToolCallID == id && strings.Contains(strings.ToLower(m.Content), "denied")
			}) {
				t.Errorf("missing denial for %s", id)
			}
		}
		return model.Message{Role: "assistant", Content: "Done."}, nil
	})
	if err := a.Run(context.Background(), "Read the files."); err != nil {
		t.Fatal(err)
	}
}

func TestGatewayCutDoesNotWriteLastFile(t *testing.T) {
	t.Setenv("GX_GATEWAY_BASE_URL", "http://localhost:8765")
	t.Setenv("AI_GATEWAY_API_KEY", "fixture")
	t.Setenv("VERCEL_OIDC_TOKEN", "")
	a, _ := newTestAgent(t, "full-access")
	a.SessionTitles = new(bool)
	requests := 0
	transport := searchGatewayTransport(func(r *http.Request) (*http.Response, error) {
		requests++
		var body struct{ Prompt []json.RawMessage }
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			return nil, err
		}
		frames := []string{`{"type":"text-delta","delta":"Done."}`, `{"type":"finish","finishReason":{"unified":"stop"}}`}
		if requests == 1 {
			frames = []string{
				`{"type":"tool-input-start","id":"a","toolName":"write_file"}`,
				`{"type":"tool-call","toolCallId":"a","toolName":"write_file","input":{"path":"confirmed.txt","content":"complete"}}`,
				`{"type":"tool-input-start","id":"b","toolName":"write_file"}`,
				`{"type":"tool-call","toolCallId":"b","toolName":"write_file","input":{"path":"unfinished.txt","content":"partial"}}`,
				`{"type":"finish","finishReason":{"unified":"length"}}`,
			}
		} else {
			data, _ := json.Marshal(body.Prompt)
			history := string(data)
			if strings.Contains(history, "unfinished.txt") || !strings.Contains(history, "confirmed.txt") || !strings.Contains(history, "smaller steps") {
				t.Error("unexpected recovery history")
			}
		}
		return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader("data: " + strings.Join(frames, "\n\ndata: ") + "\n\n"))}, nil
	})
	a.Provider = &provider.Client{Protocol: "gateway", Model: "fixture", HTTP: &http.Client{Transport: transport}}
	if err := a.Run(context.Background(), "Write two text files."); err != nil {
		t.Fatal(err)
	}
	if requests != 2 {
		t.Fatalf("got %d requests", requests)
	}
	if data, err := os.ReadFile(filepath.Join(a.Workspace.Root, "confirmed.txt")); err != nil || string(data) != "complete" {
		t.Fatal(string(data), err)
	}
	if _, err := os.Stat(filepath.Join(a.Workspace.Root, "unfinished.txt")); !os.IsNotExist(err) {
		t.Fatalf("truncated write was not withheld: %v", err)
	}
}

func TestGatewayMalformedStreamRequiresReconciliation(t *testing.T) {
	t.Setenv("GX_GATEWAY_BASE_URL", "http://localhost:8765")
	t.Setenv("AI_GATEWAY_API_KEY", "fixture")
	t.Setenv("VERCEL_OIDC_TOKEN", "")
	a, storage := newTestAgent(t, "full-access")
	path := filepath.Join(storage, "trace.log")
	t.Setenv("GX_TRACE_LOG", path)
	t.Setenv("GX_TRACE_SCOPES", "agent,gateway")
	off := false
	a.SessionTitles = &off
	a.CacheWarming = &off
	attempts := 0
	a.Provider = &provider.Client{Protocol: "gateway", Model: "fixture", HTTP: &http.Client{Transport: searchGatewayTransport(func(r *http.Request) (*http.Response, error) {
		var body struct {
			ToolChoice struct{ Type string }
			Prompt     json.RawMessage
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			return nil, err
		}
		attempts++
		frames := []string{`{"type":"tool-input-start","toolName":"remote_action","providerExecuted":true,"id":"c1"}`, `{"type":`}
		if attempts > 1 {
			if body.ToolChoice.Type != "none" || !strings.Contains(string(body.Prompt), model.ReconcileProviderTool.Prompt()) {
				t.Errorf("missing reconciliation on attempt %d", attempts)
			}
			frames = []string{`{"type":"text-delta","delta":"Recovered."}`, `{"type":"finish","finishReason":{"unified":"stop"}}`}
		}
		return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader("data: " + strings.Join(frames, "\n\ndata: ") + "\n\n"))}, nil
	})}}
	if err := a.Run(context.Background(), "private test prompt"); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	trace := string(data)
	if attempts != 2 || strings.Contains(trace, "private test prompt") {
		t.Fatal(attempts, trace)
	}
	for _, want := range []string{"event=prompt_start ", "event=prompt_finish ", "outcome_kind=assistant", "recovery=reconcile_tool replay_safe=false retry=true"} {
		if strings.Count(trace, want) != 1 {
			t.Fatal(want, trace)
		}
	}
}

func TestGatewayDropAfterMalformedCallFeedback(t *testing.T) {
	t.Setenv("GX_GATEWAY_BASE_URL", "http://localhost:8765")
	t.Setenv("AI_GATEWAY_API_KEY", "fixture")
	t.Setenv("VERCEL_OIDC_TOKEN", "")
	for _, restart := range []bool{false, true} {
		t.Run(fmt.Sprintf("restart=%v", restart), func(t *testing.T) {
			ctx, cancel := context.WithCancelCause(context.Background())
			defer cancel(nil)
			a, storage := newTestAgent(t, "full-access")
			path := filepath.Join(storage, "retry.log")
			t.Setenv("GX_TRACE_LOG", path)
			t.Setenv("GX_TRACE_SCOPES", "gateway")
			off := false
			a.SessionTitles = &off
			a.CacheWarming = &off
			attempt := 0
			a.Provider = &provider.Client{Protocol: "gateway", Model: "fixture", HTTP: &http.Client{Transport: searchGatewayTransport(func(r *http.Request) (*http.Response, error) {
				var body struct {
					ToolChoice struct{ Type string }
					Prompt     json.RawMessage
				}
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					return nil, err
				}
				if restart && attempt == 1 && ctx.Err() == nil {
					cancel(ErrSessionClosing)
					return nil, ctx.Err()
				}
				attempt++
				var frames []string
				switch attempt {
				case 1:
					frames = []string{`{"type":"tool-call","toolName":"write_file","toolCallId":"discard","input":{"path":"discard","content":"never"}}`, `{"type":"finish","finishReason":{"unified":"error","raw":"MALFORMED_FUNCTION_CALL"}}`}
				case 2:
					frames = []string{"[DONE]"}
				default:
					frames = []string{`{"type":"text-delta","delta":"Done."}`, `{"type":"finish","finishReason":{"unified":"stop"}}`}
				}
				if attempt > 1 {
					prompt := string(body.Prompt)
					if body.ToolChoice.Type == "none" || strings.Count(prompt, "MALFORMED_FUNCTION_CALL") != 1 || strings.Contains(prompt, model.RegenerateLocalTool.Prompt()) != (attempt == 3) {
						t.Errorf("wrong recovery on attempt %d: %s", attempt, prompt[max(0, len(prompt)-450):])
					}
				}
				return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader("data: " + strings.Join(frames, "\n\ndata: ") + "\n\n"))}, nil
			})}}
			err := a.Run(ctx, "Write a fixture.")
			if restart {
				if ctx.Err() == nil || err == nil || !a.Session.HasPendingTurn() {
					t.Fatal("request was not suspended", err)
				}
				id := a.Session.ID()
				if err := a.Session.Close(); err != nil {
					t.Fatal(err)
				}
				a.Session, err = session.OpenID(storage, a.Workspace.Root, id)
				if err != nil {
					t.Fatal(err)
				}
				saved := a.Session.RequestRetry()
				if !saved.FeedbackPending || saved.ToolRecovery != model.RegenerateLocalTool {
					t.Fatal(saved)
				}
				err = a.ResumeRequest(context.Background())
			}
			if err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(filepath.Join(a.Workspace.Root, "discard")); !os.IsNotExist(err) {
				t.Fatal("discarded tool ran", err)
			}
			trace, err := os.ReadFile(path)
			if err != nil || attempt != 3 || !strings.Contains(string(trace), "recovery=regenerate_tool") {
				t.Fatal(attempt, err, string(trace))
			}
		})
	}
}

func TestGatewayMixedToolFailureRecovery(t *testing.T) {
	t.Setenv("GX_GATEWAY_BASE_URL", "http://localhost:8765")
	t.Setenv("AI_GATEWAY_API_KEY", "fixture")
	t.Setenv("VERCEL_OIDC_TOKEN", "")
	for _, tc := range []struct {
		name      string
		recovery  model.ToolRecovery
		violation bool
	}{
		{"provider_publish", model.ReconcileProviderTool, false},
		{"provider_update", model.ReconcileProviderTool, true},
		{"exa_search", model.RepeatProviderSearch, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, _ := newTestAgent(t, "full-access")
			off := false
			a.SessionTitles = &off
			a.CacheWarming = &off
			attempt := 0
			a.Provider = &provider.Client{Protocol: "gateway", Model: "fixture", HTTP: &http.Client{Transport: searchGatewayTransport(func(r *http.Request) (*http.Response, error) {
				var body struct {
					ToolChoice struct{ Type string }
					Prompt     json.RawMessage
				}
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					return nil, err
				}
				attempt++
				frames := []string{
					fmt.Sprintf(`{"type":"tool-call","toolName":%q,"toolCallId":"remote","input":{},"providerExecuted":true}`, tc.name),
					`{"type":"tool-result","toolCallId":"remote","result":{"receipt":"already-completed"}}`,
					`{"type":"tool-call","toolName":"write_file","toolCallId":"local","input":{"path":"must-not-run","content":"never"}}`,
					`{"type":"finish","finishReason":{"unified":"error","raw":"provider_error"}}`,
				}
				if attempt > 1 {
					prompt := string(body.Prompt)
					if strings.Count(prompt, "already-completed") != 1 || strings.Contains(prompt, "must-not-run") {
						t.Error("retry must retain only the confirmed provider result")
					}
					if (body.ToolChoice.Type == "none") != (tc.recovery == model.ReconcileProviderTool) || !strings.Contains(prompt, tc.recovery.Prompt()) {
						t.Errorf("expected %s, got tool choice %q and %s", tc.recovery, body.ToolChoice.Type, prompt[max(0, len(prompt)-230):])
					}
					if tc.violation {
						frames = []string{frames[2], `{"type":"finish","finishReason":{"unified":"tool-calls"}}`}
					} else {
						frames = []string{`{"type":"text-delta","delta":"Recovered."}`, `{"type":"finish","finishReason":{"unified":"stop"}}`}
					}
				}
				return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader("data: " + strings.Join(frames, "\n\ndata: ") + "\n\n"))}, nil
			})}}
			err := a.Run(context.Background(), "Handle the mixed response.")
			var review provider.ToolReviewRequired
			if tc.violation {
				if !errors.As(err, &review) {
					t.Fatal("expected a tool review", err)
				}
			} else if err != nil {
				t.Fatal(err)
			}
			if attempt != 2 {
				t.Fatal(attempt)
			}
			if _, err := os.Stat(filepath.Join(a.Workspace.Root, "must-not-run")); !os.IsNotExist(err) {
				t.Fatal("discarded tool ran", err)
			}
		})
	}
}
