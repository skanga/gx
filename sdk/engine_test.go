package sdk_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"gx/sdk"
)

type transport func(*http.Request) (*http.Response, error)

func (f transport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
func response(r *http.Request, data string) *http.Response {
	return &http.Response{Request: r, StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: io.NopCloser(strings.NewReader("data: " + data + "\n\ndata: [DONE]\n\n"))}
}
func TestToolAndResume(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "note.txt"), []byte("content from file"), 0600); err != nil {
		t.Fatal(err)
	}
	var requests, approvals int
	opts := sdk.Options{Workspace: root, StateDir: t.TempDir(), Model: "fixture", APIKey: "fixture",
		Confirm: func(ctx context.Context, proposal string) (bool, error) {
			approvals++
			if !strings.Contains(proposal, "note.txt") {
				t.Fatalf("unexpected approval: %s", proposal)
			}
			return true, nil
		},
		HTTPClient: &http.Client{Transport: transport(func(r *http.Request) (*http.Response, error) {
			if r.URL.Path == "/v1/models" {
				return &http.Response{Request: r, StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"data":[{"id":"fixture"}]}`))}, nil
			}
			body, err := io.ReadAll(r.Body)
			if err != nil {
				return nil, err
			}
			if !strings.HasSuffix(r.URL.Path, "/chat/completions") {
				t.Fatalf("unexpected request: %s", r.URL.Path)
			}
			requests++
			switch requests {
			case 1:
				return response(r, `{"choices":[{"delta":{"tool_calls":[{"index":0,"id":"read1","type":"function","function":{"name":"read_file","arguments":"{\"path\":\"note.txt\"}"}}]},"finish_reason":"tool_calls"}]}`), nil
			case 2, 3:
				if !strings.Contains(string(body), "content from file") {
					t.Fatalf("missing tool result in request %d", requests)
				}
				return response(r, `{"choices":[{"delta":{"content":"Checked."},"finish_reason":"stop"}]}`), nil
			}
			return nil, errors.New("unexpected extra request")
		})}}
	e, err := sdk.Open(opts)
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	out, err := e.Prompt(context.Background(), "Read note.txt.")
	if err != nil || out != "Checked." {
		t.Fatalf("%q %v", out, err)
	}
	opts.SessionID = e.ID()
	if err = e.Close(); err != nil {
		t.Fatal(err)
	}
	opts.Model = ""
	resumed, err := sdk.Open(opts)
	if err != nil {
		t.Fatal(err)
	}
	defer resumed.Close()
	out, err = resumed.Prompt(context.Background(), "Recall the note.")
	if err != nil || out != "Checked." || approvals != 1 || requests != 3 {
		t.Fatalf("resume: %q %v approvals=%d requests=%d", out, err, approvals, requests)
	}
}

func TestCloseCancelsActivePrompt(t *testing.T) {
	started := make(chan struct{})
	e, err := sdk.Open(sdk.Options{Workspace: t.TempDir(), StateDir: t.TempDir(), Model: "fixture", APIKey: "fixture", HTTPClient: &http.Client{Transport: transport(func(r *http.Request) (*http.Response, error) {
		close(started)
		<-r.Context().Done()
		return nil, r.Context().Err()
	})}})
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	done := make(chan error, 1)
	go func() { _, err := e.Prompt(context.Background(), "wait"); done <- err }()
	select {
	case <-started:
	case err := <-done:
		t.Fatalf("ended before request: %v", err)
	}
	if _, err := e.Prompt(context.Background(), "again"); !errors.Is(err, sdk.ErrBusy) {
		t.Fatalf("overlap: %v", err)
	}
	if err := e.Close(); err != nil {
		t.Fatal(err)
	}
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("cancel: %v", err)
	}
	if _, err := e.Prompt(context.Background(), "after close"); err == nil {
		t.Fatal("prompt accepted after close")
	}
}

func TestHostInstructionMessages(t *testing.T) {
	for _, prompt := range []string{"", "Only host instructions.", "First.\n\nSecond."} {
		t.Run(prompt, func(t *testing.T) {
			root := t.TempDir()
			if err := os.WriteFile(filepath.Join(root, "AGENTS.md"), []byte("Project guidance"), 0600); err != nil {
				t.Fatal(err)
			}
			var messages []struct{ Role, Content string }
			client := &http.Client{Transport: transport(func(r *http.Request) (*http.Response, error) {
				if r.URL.Path == "/v1/models" {
					return &http.Response{Request: r, StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"data":[{"id":"fixture"}]}`))}, nil
				}
				var payload struct {
					Messages []struct{ Role, Content string }
				}
				if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
					return nil, err
				}
				messages = payload.Messages
				return response(r, `{"choices":[{"delta":{"content":"Done"},"finish_reason":"stop"}]}`), nil
			})}
			engine, err := sdk.Open(sdk.Options{Workspace: root, StateDir: t.TempDir(), Model: "fixture", APIKey: "fixture", HTTPClient: client, HostInstructions: &prompt})
			if err != nil {
				t.Fatal(err)
			}
			defer engine.Close()
			if _, err := engine.Prompt(context.Background(), "Hello"); err != nil {
				t.Fatal(err)
			}
			var got, want []string
			for _, m := range messages {
				if m.Role == "system" {
					got = append(got, m.Content)
				}
			}
			if prompt != "" {
				want = []string{prompt}
			}
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("system messages = %q, want %q", got, want)
			}
		})
	}
}

func TestModelEffortInChatRequest(t *testing.T) {
	for _, tc := range []struct{ effort, want string }{
		{"high", "high"}, {"custom-name", "custom-name"}, {"auto", ""}, {"default", ""}, {"Adaptive", ""},
	} {
		t.Run(tc.effort, func(t *testing.T) {
			calls := 0
			opts := sdk.Options{Workspace: t.TempDir(), StateDir: t.TempDir(), Model: "fixture", APIKey: "test", Effort: tc.effort}
			opts.HTTPClient = &http.Client{Transport: transport(func(r *http.Request) (*http.Response, error) {
				if !strings.HasSuffix(r.URL.Path, "/chat/completions") {
					return nil, errors.New("unexpected request: " + r.URL.Path)
				}
				calls++
				var body map[string]json.RawMessage
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					return nil, err
				}
				effort := string(body["reasoning_effort"])
				want := ""
				if tc.want != "" {
					want = `"` + tc.want + `"`
				}
				if effort != want {
					t.Errorf("request reasoning_effort = %s for option %q", effort, tc.effort)
				}
				return response(r, `{"choices":[{"delta":{"content":"OK"},"finish_reason":"stop"}]}`), nil
			})}
			e, err := sdk.Open(opts)
			if err != nil {
				t.Fatal(err)
			}
			defer e.Close()
			_, err = e.Prompt(context.Background(), "hi")
			if err != nil || calls != 1 {
				t.Fatalf("calls=%d err=%v", calls, err)
			}
		})
	}
}

func TestCustomChatProviderRequest(t *testing.T) {
	definition := json.RawMessage(`{"local":{"protocol":"openai-chat-completions","base_url":"https://provider.invalid/v1","auth":{"type":"none"},"model_metadata":{"local-model":{"max_output_tokens":400,"output_limit_field":"max_completion_tokens","request":{"temperature":0.2},"reasoning_efforts":{"high":{"reasoning_effort":"high","temperature":0.7}}}}}}`)
	opts := sdk.Options{Workspace: t.TempDir(), StateDir: t.TempDir(), Provider: "local", CustomProvider: definition, APIKey: "host-key", Model: "local-model", Effort: "high"}
	opts.HTTPClient = &http.Client{Transport: transport(func(r *http.Request) (*http.Response, error) {
		if r.URL.String() != "https://provider.invalid/v1/chat/completions" || r.Header.Get("Authorization") != "Bearer host-key" {
			t.Fatal("unexpected provider endpoint or authorization")
		}
		var body map[string]json.RawMessage
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			return nil, err
		}
		for key, want := range map[string]string{"model": `"local-model"`, "reasoning_effort": `"high"`, "temperature": "0.7", "max_completion_tokens": "400"} {
			if got := string(body[key]); got != want {
				t.Errorf("%s = %s, want %s", key, got, want)
			}
		}
		return response(r, `{"choices":[{"delta":{"content":"local reply"},"finish_reason":"stop"}]}`), nil
	})}
	e, err := sdk.Open(opts)
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	out, err := e.Prompt(context.Background(), "hello")
	if err != nil || out != "local reply" {
		t.Fatalf("reply %q: %v", out, err)
	}
}

func TestCodexModelValidation(t *testing.T) {
	for _, tc := range []struct {
		effort           string
		outage, rejected bool
	}{
		{"high", false, false}, {"max", false, true}, {"max", true, false}, {"default", false, false},
	} {
		calls := 0
		opts := sdk.Options{Workspace: t.TempDir(), StateDir: t.TempDir(), Provider: "codex", Model: "fixture", Effort: tc.effort, APIKey: "test"}
		opts.HTTPClient = &http.Client{Transport: transport(func(r *http.Request) (*http.Response, error) {
			calls++
			if !strings.HasSuffix(r.URL.Path, "/models") {
				t.Fatalf("unexpected URL %s", r.URL.Path)
			}
			if tc.outage {
				return nil, errors.New("catalog offline")
			}
			const catalog = `{"models":[{"slug":"fixture","visibility":"list","supported_in_api":true,"supported_reasoning_levels":[{"effort":"high"}]},{"slug":"gpt-5.6-luna","visibility":"list","supported_in_api":true}]}`
			return &http.Response{Request: r, StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(catalog))}, nil
		})}
		e, err := sdk.Open(opts)
		if e != nil {
			e.Close()
		}
		var unsupported *sdk.ModelOptionError
		if tc.rejected {
			if !errors.As(err, &unsupported) || unsupported.Model != "fixture" || unsupported.Capability != "effort" {
				t.Fatalf("%+v: %v", tc, err)
			}
		} else if err != nil {
			t.Fatalf("%+v: %v", tc, err)
		}
		if (calls == 0) != (tc.effort == "default") {
			t.Fatalf("%+v: catalog requests = %d", tc, calls)
		}
	}
}

func TestMemorySessionCheckpointResume(t *testing.T) {
	var requests int
	opts := sdk.Options{Workspace: t.TempDir(), StateDir: t.TempDir(), Model: "fixture", APIKey: "fixture", InMemory: true,
		HTTPClient: &http.Client{Transport: transport(func(r *http.Request) (*http.Response, error) {
			if r.URL.Path == "/v1/models" {
				return &http.Response{Request: r, StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"data":[{"id":"fixture"}]}`))}, nil
			}
			body, err := io.ReadAll(r.Body)
			if err != nil {
				return nil, err
			}
			requests++
			if requests == 2 && !strings.Contains(string(body), "Remember the note.") {
				t.Error("restored model request lost the first turn")
			}
			return response(r, `{"choices":[{"delta":{"content":"Noted."},"finish_reason":"stop"}]}`), nil
		})}}
	var firstID string
	for _, prompt := range []string{"Remember the note.", "Recall it."} {
		e, err := sdk.Open(opts)
		if err != nil {
			t.Fatal(err)
		}
		if e.ID() == "" || e.ID() == firstID {
			t.Fatal("in-memory session needs a fresh protocol ID")
		}
		firstID = e.ID()
		if got, err := e.Prompt(context.Background(), prompt); got != "Noted." || err != nil {
			t.Fatalf("prompt returned %q, %v", got, err)
		}
		opts.Checkpoint, err = e.Checkpoint()
		if err != nil {
			t.Fatal(err)
		}
		if err := e.Close(); err != nil {
			t.Fatal(err)
		}
	}
	if requests != 2 {
		t.Fatalf("expected two model requests, got %d", requests)
	}
}

func TestHostProvidersRequireExplicitTransport(t *testing.T) {
	for _, name := range []string{"google", "grok"} {
		t.Run(name, func(t *testing.T) {
			opts := sdk.Options{Provider: name, Model: "fixture", Workspace: t.TempDir(), StateDir: t.TempDir()}
			for _, client := range []*http.Client{nil, {}, {Transport: http.DefaultTransport}} {
				opts.HTTPClient = client
				if client != nil && client.Transport != nil {
					opts.APIKey = "ambiguous"
				}
				engine, err := sdk.Open(opts)
				if err == nil {
					engine.Close()
					t.Fatal("unexpected provider startup")
				}
				if !strings.Contains(err.Error(), "host-authorized HTTP transport") {
					t.Fatal(err)
				}
			}
		})
	}
}
