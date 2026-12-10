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
	"reflect"
	"strings"
	"testing"
	"unicode/utf8"

	"gx/internal/model"
	"gx/internal/provider"
	"gx/internal/session"
)

func TestCompactCancelRetryAndFork(t *testing.T) {
	a, root := newTestAgent(t, "ask")
	for _, p := range []string{"first", "second", "third"} {
		for _, m := range []model.Message{{Role: "user", Content: p}, {Role: "assistant", Content: "finished " + p}} {
			if err := a.Session.Append(m); err != nil {
				t.Fatal(err)
			}
		}
	}
	var journal []json.RawMessage
	a.Journal = func(kind string, data any) error {
		if kind != "history_replaced" {
			t.Fatalf("unexpected event %s", kind)
		}
		raw, err := json.Marshal(map[string]any{"format": "libfx-journal-v1", "events": []any{map[string]any{
			"v": 1, "seq": len(journal) + 1, "turn": 1, "type": kind, "data": data,
		}}})
		journal = append(journal, raw)
		return err
	}
	original := a.Session.Messages()
	originalContext := a.Session.ContextMessages()
	ctx, cancel := context.WithCancel(context.Background())
	a.Provider = turnFunc(func(context.Context, []model.Message, []model.Tool, func(string)) (model.Message, error) {
		cancel()
		return model.Message{Role: "assistant", Content: "partial summary"}, nil
	})
	if _, err := a.Compact(ctx, ""); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancel: %v", err)
	}
	if !reflect.DeepEqual(originalContext, a.Session.ContextMessages()) {
		t.Fatal("interrupted compaction changed context")
	}
	a.Provider = turnFunc(func(context.Context, []model.Message, []model.Tool, func(string)) (model.Message, error) {
		return model.Message{Role: "assistant", Content: "saved notes"}, nil
	})
	for i := 0; i < 2; i++ {
		if _, err := a.Compact(context.Background(), ""); err != nil {
			t.Fatal(err)
		}
	}
	if len(journal) != 2 {
		t.Fatalf("expected two completed compactions, got %d", len(journal))
	}
	restored := session.NewEphemeral(t.TempDir())
	if err := restored.RestoreJournal(nil, [][]byte{journal[0], journal[1]}, nil); err != nil {
		t.Fatal(err)
	}
	got, err := restored.EngineCheckpoint()
	if err != nil {
		t.Fatal(err)
	}
	want, err := a.Session.EngineCheckpoint()
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(want) {
		t.Fatal("journal replay changed the compacted checkpoint")
	}
	if !reflect.DeepEqual(original, a.Session.Messages()) {
		t.Fatal("compaction changed transcript")
	}
	for index := 0; index < 3; index++ {
		fork, _, err := a.Session.ForkBefore(root, index)
		if err != nil {
			t.Fatal(err)
		}
		history := fork.ContextMessages()
		if err := fork.Close(); err != nil {
			t.Fatal(err)
		}
		if len(history) != min(index, 1) {
			t.Fatalf("fork %d: %v", index, history)
		}
		if index > 0 && (!strings.Contains(history[0].Content, "saved notes") || !strings.Contains(history[0].Content, original[2*(index-1)].Content)) {
			t.Fatalf("wrong fork context: %v", history)
		}
		if index == 2 && (!strings.Contains(history[0].Content, "L1") || strings.Contains(history[0].Content, "finished first")) {
			t.Fatalf("older checkpoint was not folded: %v", history)
		}
	}
}

func TestSummaryOverflowRetriesSmallerExcerpts(t *testing.T) {
	a, _ := newTestAgent(t, "ask")
	for _, p := range []string{strings.Repeat("測試 ", 1000), "next"} {
		if err := a.Session.Append(model.Message{Role: "user", Content: p}); err != nil {
			t.Fatal(err)
		}
	}
	originalContext := a.Session.ContextMessages()
	attempts, previous := 0, 0
	a.Provider = turnFunc(func(_ context.Context, m []model.Message, _ []model.Tool, _ func(string)) (model.Message, error) {
		attempts++
		size := 0
		for _, msg := range m {
			size += len(msg.Content)
			if !utf8.ValidString(msg.Content) {
				t.Fatal("split character")
			}
		}
		if attempts > 1 && size >= previous {
			t.Fatalf("attempt %d grew to %d from %d", attempts, size, previous)
		}
		previous = size
		return model.Message{}, model.ErrContextOverflow
	})
	if _, err := a.Compact(context.Background(), ""); !errors.Is(err, model.ErrContextOverflow) || attempts != 4 {
		t.Fatalf("attempts = %d, error = %v", attempts, err)
	}
	if !reflect.DeepEqual(originalContext, a.Session.ContextMessages()) {
		t.Fatal("failed compaction changed context")
	}
}

func TestResumeRefoldsReasoningFromBeforeCheckpoint(t *testing.T) {
	a, root := newTestAgent(t, "ask")
	prior := &model.CodexReplay{Model: "gpt-6-astra", Items: []model.ReasoningItem{{Encrypted: "original"}}}
	for _, m := range []model.Message{{Role: "user", Content: "old"}, {Role: "assistant", Content: "done"}, {Role: "user", Content: "retained"}, {Role: "assistant", Content: "saved answer", Codex: prior}} {
		if err := a.Session.Append(m); err != nil {
			t.Fatal(err)
		}
	}
	// Reproduce a checkpoint made by an older gx that retained the second turn.
	if err := a.Session.SaveCheckpoint(0, 2, "first summary", session.CompactionFollowUp{}, ""); err != nil {
		t.Fatal(err)
	}
	reopen := func() {
		t.Helper()
		id := a.Session.ID()
		if err := a.Session.Close(); err != nil {
			t.Fatal(err)
		}
		var err error
		a.Session, err = session.OpenID(root, a.Workspace.Root, id)
		if err != nil {
			t.Fatal(err)
		}
	}
	reopen()
	// The failed summary must leave the checkpoint and its archive intact.
	failures := 0
	a.Provider = turnFunc(func(_ context.Context, _ []model.Message, tools []model.Tool, _ func(string)) (model.Message, error) {
		if len(tools) > 0 {
			t.Fatal("sent the conversation before repairing its checkpoint")
		}
		failures++
		return model.Message{}, model.ErrContextOverflow
	})
	if err := a.Run(context.Background(), "retry this later"); !errors.Is(err, model.ErrContextOverflow) || failures != 4 || !a.Session.NeedsReasoningRefold() {
		t.Fatalf("failed summary: attempts=%d err=%v", failures, err)
	}
	calls := 0
	a.Provider = turnFunc(func(_ context.Context, h []model.Message, tools []model.Tool, _ func(string)) (model.Message, error) {
		calls++
		for _, m := range h {
			if m.Codex != nil {
				t.Fatal("replayed bound reasoning across a summary")
			}
		}
		if len(tools) == 0 {
			return model.Message{Role: "assistant", Content: "updated work notes"}, nil
		}
		if h[len(h)-1].Content != "continue" {
			t.Fatal("lost current user prompt", h)
		}
		return model.Message{Role: "assistant", Content: "new answer", Codex: prior}, nil
	})
	if err := a.Run(context.Background(), "continue"); err != nil {
		t.Fatal(err)
	}
	if calls < 2 {
		t.Fatal("sent conversation without first folding retained reasoning")
	}
	reopen()
	if a.Session.NeedsReasoningRefold() {
		t.Fatal("new reasoning should survive resume")
	}
	found := false
	for _, m := range a.Session.ContextMessages() {
		if m.Codex != nil {
			if m.Content != "new answer" || m.Codex.Items[0].Encrypted != "original" {
				t.Fatal(m)
			}
			found = true
		}
	}
	if !found || a.Session.Messages()[3].Codex == nil {
		t.Fatal("lost new replay or archived replay")
	}
}

type bindingProvider struct{ turnFunc }

func (bindingProvider) BindsReasoning() bool { return true }

func TestManualCompactionFoldsBoundTurns(t *testing.T) {
	for _, tc := range []struct {
		name        string
		callerBinds bool
		replay      string
		remaining   int
	}{
		{"active model binds", true, "", 0},
		{"retained model binds", false, "gpt-6", 0},
		{"retained model allows replay", false, "gpt-5", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, _ := newTestAgent(t, "ask")
			assistant := model.Message{Role: "assistant", Content: "second answer"}
			if tc.replay != "" {
				assistant.Codex = &model.CodexReplay{Model: tc.replay, Items: []model.ReasoningItem{{Encrypted: "opaque"}}}
			}
			for _, m := range []model.Message{{Role: "user", Content: "first"}, {Role: "assistant", Content: "first answer"}, {Role: "user", Content: "second"}, assistant} {
				if err := a.Session.Append(m); err != nil {
					t.Fatal(err)
				}
			}
			fn := turnFunc(func(_ context.Context, h []model.Message, _ []model.Tool, _ func(string)) (model.Message, error) {
				for _, m := range h {
					if m.Codex != nil {
						t.Fatal("opaque replay in summary request")
					}
				}
				return model.Message{Role: "assistant", Content: "summary"}, nil
			})
			a.Provider = fn
			if tc.callerBinds {
				a.Provider = bindingProvider{fn}
			}
			if _, err := a.Compact(context.Background(), ""); err != nil {
				t.Fatal(err)
			}
			users := 0
			for _, m := range a.Session.ContextMessages() {
				if m.Role == "user" {
					users++
				}
			}
			if users != tc.remaining {
				t.Fatalf("kept %d raw turns, want %d", users, tc.remaining)
			}
		})
	}
}

func TestCancelCompactionDuringFollowUp(t *testing.T) {
	a, _ := newTestAgent(t, "ask")
	call := toolCall("read", "read_file", map[string]string{"path": "README.md"})
	for _, m := range []model.Message{{Role: "user", Content: "inspect"}, {Role: "assistant", Calls: []model.Call{call}}, {Role: "tool", ToolCallID: call.ID, Content: "file"}, {Role: "assistant", Content: "done"}, {Role: "user", Content: "continue"}} {
		if err := a.Session.Append(m); err != nil {
			t.Fatal(err)
		}
	}
	original := a.Session.ContextMessages()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	calls := 0
	a.Provider = turnFunc(func(context.Context, []model.Message, []model.Tool, func(string)) (model.Message, error) {
		calls++
		if calls == 2 {
			cancel()
			return model.Message{}, context.Canceled
		}
		return model.Message{Role: "assistant", Content: "Initial summary."}, nil
	})
	if _, err := a.Compact(ctx, ""); !errors.Is(err, context.Canceled) || calls != 2 {
		t.Fatalf("calls=%d err=%v", calls, err)
	}
	if !reflect.DeepEqual(original, a.Session.ContextMessages()) {
		t.Fatal("cancelled follow-up saved a checkpoint")
	}
}

func TestGatewayFallbackCheckpointSurvivesResume(t *testing.T) {
	t.Run("standard", func(t *testing.T) {
		gatewayFallbackCheckpoint(t, "anthropic/claude-opus-5.5", "openai/gpt-6-sol", false)
	})
	t.Run("token-pass", func(t *testing.T) { gatewayFallbackCheckpoint(t, "zai/glm-5.3", "deepseek/deepseek-v4.1-flash", true) })
}

func gatewayFallbackCheckpoint(t *testing.T, primary, fallback string, paid bool) {
	a, root := newTestAgent(t, "ask")
	for _, m := range []model.Message{{Role: "user", Content: "remember this"}, {Role: "assistant", Content: "remembered"}, {Role: "user", Content: "next"}, {Role: "assistant", Content: "finished"}} {
		if err := a.Session.Append(m); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("GX_GATEWAY_BASE_URL", "http://localhost:8196")
	t.Setenv("AI_GATEWAY_API_KEY", "fixture-key")
	previous := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = previous })
	resumed := false
	var asked []string
	http.DefaultTransport = visionTransport(func(r *http.Request) (*http.Response, error) {
		body := ""
		if r.URL.Path == "/coding-agent/v1/models" {
			body = fmt.Sprintf(`{"data":[{"id":%q,"token_pass":%t,"tags":["tool-use"]},{"id":%q,"token_pass":%t,"tags":["tool-use"]}]}`, primary, paid, fallback, paid)
		} else {
			name := r.Header.Get("ai-language-model-id")
			asked = append(asked, name)
			raw, err := io.ReadAll(r.Body)
			if err != nil {
				return nil, err
			}
			switch {
			case resumed:
				if name != primary || !strings.Contains(string(raw), "checkpoint fixture") {
					t.Fatalf("wrong resumed model or missing checkpoint: %s", name)
				}
				if !strings.Contains(string(raw), `"toolCallId":"after-resume"`) {
					body = "data: " + `{"type":"tool-call","toolCallId":"after-resume","toolName":"read_file","input":{"path":"fixture.txt"}}` + "\n\ndata: " + `{"type":"finish","finishReason":{"unified":"tool-calls"}}` + "\n\n"
					break
				}
				if !strings.Contains(string(raw), "saved file contents") {
					t.Fatal("missing tool result")
				}
				body = "data: " + `{"type":"text-delta","delta":"done"}` + "\n\n"
			case name == fallback:
				body = "data: " + `{"type":"text-delta","delta":"checkpoint fixture"}` + "\n\n"
			case name != primary:
				t.Fatalf("unexpected summary model %s", name)
			}
			if !strings.Contains(body, `"type":"finish"`) {
				body += "data: " + `{"type":"finish","finishReason":{"unified":"stop"}}` + "\n\n"
			}
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
	})
	a.Provider = &provider.Client{Protocol: "gateway", Model: primary}
	if ok, err := a.Compact(context.Background(), ""); !ok || err != nil {
		t.Fatalf("compact: %v, %v", ok, err)
	}
	if len(asked) < 2 || asked[0] != primary || asked[1] != fallback {
		t.Fatal(asked)
	}
	id := a.Session.ID()
	if err := a.Session.Close(); err != nil {
		t.Fatal(err)
	}
	var err error
	a.Session, err = session.OpenID(root, a.Workspace.Root, id)
	if err != nil {
		t.Fatal(err)
	}
	resumed = true
	a.Mode = "full-access"
	if err := os.WriteFile(filepath.Join(a.Workspace.Root, "fixture.txt"), []byte("saved file contents"), 0600); err != nil {
		t.Fatal(err)
	}
	before := len(asked)
	if err := a.Run(context.Background(), "Read fixture.txt"); err != nil || len(asked) != before+2 {
		t.Fatalf("resume: %v calls=%v", err, asked)
	}
}

type failingSummaryProvider struct {
	turnFunc
	names       []string
	fallbackErr error
}

func (*failingSummaryProvider) SummaryModels() (string, string) { return "primary", "fallback" }
func (p *failingSummaryProvider) SummaryTurn(_ context.Context, name string, _ []model.Message, _ func(string)) (model.Message, error) {
	p.names = append(p.names, name)
	if name == "primary" {
		return model.Message{}, model.ErrContextOverflow
	}
	return model.Message{}, p.fallbackErr
}

func TestGatewaySummaryOverflowAndCancellation(t *testing.T) {
	for _, cancelled := range []bool{false, true} {
		a, _ := newTestAgent(t, "ask")
		for _, prompt := range []string{"older", "newer"} {
			if err := a.Session.Append(model.Message{Role: "user", Content: prompt}); err != nil {
				t.Fatal(err)
			}
		}
		p := &failingSummaryProvider{fallbackErr: errors.New("fallback failed")}
		want := model.ErrContextOverflow
		attempts := 8 // initial pair and three pairs with progressively smaller excerpts
		if cancelled {
			p.fallbackErr = context.Canceled
			want = context.Canceled
			attempts = 2
		}
		a.Provider = p
		if ok, err := a.Compact(context.Background(), ""); ok || !errors.Is(err, want) || len(p.names) != attempts {
			t.Fatalf("compact: %v, %v; requests %v", ok, err, p.names)
		}
		for i := 0; i < attempts; i += 2 {
			if p.names[i] != "primary" || p.names[i+1] != "fallback" {
				t.Fatal(p.names)
			}
		}
	}
}

type thresholdGateway struct {
	*provider.Client
	compactNext bool
}

func (c *thresholdGateway) CompactionRetention(context.Context, []model.Message, []model.Tool, uint64) (int, error) {
	if c.compactNext {
		c.compactNext = false
		return 1, nil
	}
	return 0, nil
}

func TestGatewayPrefixCheckpointAcrossResume(t *testing.T) {
	for _, tc := range []struct{ name, block, finish, marker string }{
		{"openai/gpt-6.1-sol", "data: " + `{"type":"custom","kind":"openai.compaction","providerMetadata":{"openai":{"itemId":"cmp_1","encryptedContent":"opaque-checkpoint"}}}`, "stop", "opaque-checkpoint"},
		{"anthropic/claude-fable-5.2", "data: " + `{"type":"text-start","id":"0","providerMetadata":{"anthropic":{"type":"compaction","signature":"signed-checkpoint"}}}` + "\n\ndata: " + `{"type":"text-delta","id":"0","delta":"Summary."}` + "\n\ndata: " + `{"type":"text-end","id":"0"}`, "other", "signed-checkpoint"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, root := newTestAgent(t, "ask")
			t.Setenv("GX_GATEWAY_BASE_URL", "http://localhost:8196")
			t.Setenv("AI_GATEWAY_API_KEY", "fixture")
			t.Setenv("VERCEL_OIDC_TOKEN", "")
			for _, m := range []model.Message{{Role: "user", Content: "archived-prompt"}, {Role: "assistant", Content: "archived-answer"}} {
				if err := a.Session.Append(m); err != nil {
					t.Fatal(err)
				}
			}
			requests := 0
			prev := http.DefaultTransport
			t.Cleanup(func() { http.DefaultTransport = prev })
			http.DefaultTransport = visionTransport(func(r *http.Request) (*http.Response, error) {
				body := fmt.Sprintf(`{"data":[{"id":%q,"tags":["tool-use"]}]}`, tc.name)
				if r.URL.Path != "/coding-agent/v1/models" {
					wire, err := io.ReadAll(r.Body)
					if err != nil {
						return nil, err
					}
					requests++
					checkpoint := strings.Contains(string(wire), "compactionTrigger") || strings.Contains(string(wire), `"type":"summarize"`)
					if requests == 1 {
						if !checkpoint || strings.Contains(string(wire), "retained-prompt") || !strings.Contains(string(wire), "archived-answer") {
							t.Fatalf("incorrect checkpoint request: %s", wire)
						}
						body = tc.block + "\n\ndata: " + fmt.Sprintf(`{"type":"finish","finishReason":{"unified":%q}}`, tc.finish) + "\n\n"
					} else {
						if checkpoint || !strings.Contains(string(wire), tc.marker) || !strings.Contains(string(wire), "retained-prompt") || strings.Contains(string(wire), "archived-answer") {
							t.Fatalf("incorrect continuation: %s", wire)
						}
						body = "data: " + `{"type":"text-delta","delta":"done"}` + "\n\ndata: " + `{"type":"finish","finishReason":{"unified":"stop"}}` + "\n\n"
					}
				}
				return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
			})
			a.Provider = &thresholdGateway{&provider.Client{Protocol: "gateway", Model: tc.name}, true}
			if err := a.Run(context.Background(), "retained-prompt"); err != nil {
				t.Fatal(err)
			}
			id := a.Session.ID()
			if err := a.Session.Close(); err != nil {
				t.Fatal(err)
			}
			var err error
			a.Session, err = session.OpenID(root, a.Workspace.Root, id)
			if err != nil {
				t.Fatal(err)
			}
			if err = a.Run(context.Background(), "after-resume"); err != nil {
				t.Fatal(err)
			}
			if requests != 3 {
				t.Fatal(requests)
			}
		})
	}
}

func TestGatewayCompactsCompletedStepsOfActiveTurn(t *testing.T) {
	for _, batches := range []int{1, 2} {
		t.Run(fmt.Sprintf("%d batches", batches), func(t *testing.T) { testActiveGatewayCheckpoint(t, batches) })
	}
}

func testActiveGatewayCheckpoint(t *testing.T, batches int) {
	t.Helper()
	a, root := newTestAgent(t, "full-access")
	t.Setenv("GX_GATEWAY_BASE_URL", "http://localhost:8196")
	t.Setenv("AI_GATEWAY_API_KEY", "fixture")
	t.Setenv("VERCEL_OIDC_TOKEN", "")
	const name = "openai/gpt-6.1-sol"
	const prompt = "Read both fixtures"
	if _, _, err := a.Session.Rename("Active checkpoint regression"); err != nil {
		t.Fatal(err)
	}
	for _, file := range []string{"one", "two"} {
		if err := os.WriteFile(filepath.Join(a.Workspace.Root, file), []byte("contents-of-"+file), 0600); err != nil {
			t.Fatal(err)
		}
	}
	requests := 0
	previous := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = previous })
	http.DefaultTransport = visionTransport(func(r *http.Request) (*http.Response, error) {
		body := fmt.Sprintf(`{"data":[{"id":%q,"tags":["tool-use"],"context_window":200000}]}`, name)
		if r.URL.Path != "/coding-agent/v1/models" {
			raw, err := io.ReadAll(r.Body)
			if err != nil {
				return nil, err
			}
			wire := string(raw)
			requests++
			var event string
			finish := "stop"
			switch {
			case requests <= batches:
				file := []string{"one", "two"}[requests-1]
				event = fmt.Sprintf(`{"type":"tool-call","toolCallId":"read-%s","toolName":"read_file","input":{"path":%q}}`, file, file)
				finish = "tool-calls"
			case requests == batches+1:
				wantFields := []string{"compactionTrigger", "contents-of-one", prompt}
				if batches == 2 {
					wantFields = append(wantFields, "contents-of-two")
				}
				for _, want := range wantFields {
					if !strings.Contains(wire, want) {
						t.Fatalf("compaction request missing %q", want)
					}
				}
				event = `{"type":"custom","kind":"openai.compaction","providerMetadata":{"openai":{"itemId":"active-checkpoint","encryptedContent":"sealed-state"}}}`
			case requests == batches+2 || requests == batches+3 || requests == batches+4:
				block, user := strings.Index(wire, "sealed-state"), strings.Index(wire, prompt)
				if block < 0 || user < block || strings.Contains(wire, "contents-of-") || strings.Contains(wire, `"toolCallId":"read-`) {
					t.Fatalf("wrong context after active checkpoint, block=%d user=%d", block, user)
				}
				event = `{"type":"text-delta","delta":"done"}`
			default:
				t.Fatalf("unexpected request %d", requests)
			}
			usage := ""
			if requests == batches {
				usage = `,"usage":{"inputTokens":{"total":199000}}`
			}
			body = "data: " + event + "\n\ndata: " + fmt.Sprintf(`{"type":"finish","finishReason":{"unified":%q}%s}`, finish, usage) + "\n\n"
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
	})
	var records [][]byte
	seq := 0
	replaced := false
	a.Journal = func(kind string, data any) error {
		var events []map[string]any
		appendEvent := func(kind string, data any) {
			seq++
			version := 1
			if kind == "tool_result" {
				version = 2
			}
			events = append(events, map[string]any{"v": version, "seq": seq, "turn": 1, "type": kind, "data": data})
		}
		if kind == "compacted_progress" {
			replaced = true
			pair := data.(map[string]json.RawMessage)
			appendEvent("history_replaced", pair["history"])
			appendEvent("turn_progress", pair["progress"])
		} else {
			appendEvent(kind, data)
		}
		record, err := json.Marshal(map[string]any{"format": "libfx-journal-v1", "events": events})
		if err != nil {
			return err
		}
		records = append(records, record)
		return nil
	}
	a.Provider = &provider.Client{Protocol: "gateway", Model: name}
	if err := a.Run(context.Background(), prompt); err != nil {
		t.Fatal(err)
	}
	if !replaced {
		t.Fatal("missing journal replacement or subsequent progress")
	}
	a.Journal = nil
	if calls := a.Session.CompactedTurnCalls(); len(calls) != batches || calls[0].ID != "read-one" || batches == 2 && calls[1].ID != "read-two" {
		t.Fatalf("archived calls: %v", calls)
	}
	id := a.Session.ID()
	if err := a.Session.Close(); err != nil {
		t.Fatal(err)
	}
	var err error
	a.Session, err = session.OpenID(root, a.Workspace.Root, id)
	if err != nil {
		t.Fatal(err)
	}
	if err = a.Run(context.Background(), "continue"); err != nil {
		t.Fatal(err)
	}
	// Simulate losing the live session immediately after the host's compaction append.
	a.Session = session.NewEphemeral(a.Workspace.Root)
	if err := a.Session.RestoreJournal(nil, records, nil); err != nil {
		t.Fatal(err)
	}
	if len(a.Session.AmbiguousCalls()) != 0 {
		t.Fatal("restored completed tool as ambiguous")
	}
	if err := a.ResumeRequest(context.Background()); err != nil {
		t.Fatal(err)
	}
	if requests != batches+4 {
		t.Fatalf("requests = %d", requests)
	}
}

func TestSteeringRetriesScheduledGatewayCheckpoint(t *testing.T) {
	a, _ := newTestAgent(t, "full-access")
	const name = "openai/gpt-6.1-sol"
	t.Setenv("GX_GATEWAY_BASE_URL", "http://localhost:8196")
	t.Setenv("AI_GATEWAY_API_KEY", "fixture")
	t.Setenv("VERCEL_OIDC_TOKEN", "")
	for _, m := range []model.Message{{Role: "user", Content: "older turn"}, {Role: "assistant", Content: "older answer"}} {
		if err := a.Session.Append(m); err != nil {
			t.Fatal(err)
		}
	}
	previous := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = previous })
	var checkpoints, answers int
	http.DefaultTransport = visionTransport(func(r *http.Request) (*http.Response, error) {
		body := fmt.Sprintf(`{"data":[{"id":%q,"context_window":400000,"tags":["tool-use"]}]}`, name)
		if r.URL.Path != "/coding-agent/v1/models" {
			raw, err := io.ReadAll(r.Body)
			if err != nil {
				return nil, err
			}
			frame := `{"type":"text-delta","delta":"done"}`
			if strings.Contains(string(raw), "compactionTrigger") {
				checkpoints++
				if checkpoints == 1 {
					if err := a.Session.QueueSteering("include my update", nil, ""); err != nil {
						t.Fatal(err)
					}
					return nil, r.Context().Err()
				}
				frame = `{"type":"custom","kind":"openai.compaction","providerMetadata":{"openai":{"itemId":"steered-checkpoint"}}}`
			} else {
				answers++
				for _, want := range []string{"steered-checkpoint", "new turn", "include my update"} {
					if !strings.Contains(string(raw), want) {
						t.Fatalf("answer request missing %q", want)
					}
				}
			}
			body = "data: " + frame + "\n\ndata: " + `{"type":"finish","finishReason":{"unified":"stop"}}` + "\n\n"
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
	})
	a.Provider = &provider.Client{Protocol: "gateway", Model: name}
	a.Session.SwapRequestedCompaction(name)
	if err := a.Run(context.Background(), "new turn"); err != nil {
		t.Fatal(err)
	}
	if checkpoints != 2 || answers != 1 || a.Session.SwapRequestedCompaction("") != "" {
		t.Fatalf("checkpoint attempts=%d answers=%d", checkpoints, answers)
	}
}
