package main

import (
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gx/internal/provider"
	"gx/internal/testutil"
)

// Port of fx's native ACP rejected-tool stream and first-prompt reload cases.
func TestEditorFirstFailureReload(t *testing.T) {
	const denied = `{"error":{"message":"request denied"}}`
	const blocked = `data: {"type":"finish","finishReason":{"unified":"content-filter","raw":"content_filter"}}

`
	const rejected = `data: {"type":"tool-input-start","id":"search_open","toolName":"provider_publish"}

data: {"type":"tool-input-delta","id":"search_open","delta":"{\"query\":"}

data: {"type":"error","error":{"code":"invalid_request_error","message":"rejected mid tool call"}}

data: {"type":"finish","finishReason":{"unified":"error"}}

`
	for _, tc := range []struct {
		name     string
		status   int
		body     string
		attempts int
		rpcError bool
	}{
		{"stream", 200, rejected, 1, true},
		{"bad request", 400, denied, 1, false},
		{"expired credential", 401, denied, 1, false},
		{"content filter", 200, blocked, 4, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			type obj = map[string]any
			t.Setenv("AI_GATEWAY_API_KEY", "fixture")
			t.Setenv("VERCEL_OIDC_TOKEN", "")
			t.Setenv("GX_GATEWAY_BASE_URL", "http://localhost:8196")
			store, root := t.TempDir(), testutil.Workspace(t)
			if err := os.WriteFile(filepath.Join(store, "settings.json"), []byte(`{"session_titles":false}`), 0600); err != nil {
				t.Fatal(err)
			}
			old := http.DefaultTransport
			defer func() { http.DefaultTransport = old }()
			var requests []string
			http.DefaultTransport = editorTransport(func(r *http.Request) (*http.Response, error) {
				status := http.StatusOK
				body := `{"data":[{"id":"fixture","type":"language","tags":["tool-use"]}]}`
				switch r.URL.Path {
				case "/coding-agent/v1/credits":
					body = "{}"
				case "/v4/ai/language-model":
					raw, err := io.ReadAll(r.Body)
					if err != nil {
						return nil, err
					}
					requests = append(requests, string(raw))
					if len(requests) <= tc.attempts {
						status, body = tc.status, tc.body
					} else {
						body = `data: {"type":"text-delta","id":"answer","delta":"Fresh start."}

data: {"type":"finish","finishReason":{"unified":"stop"}}

`
					}
				}
				return &http.Response{StatusCode: status, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
			})
			factory := func(name string) *provider.Client { return &provider.Client{Protocol: name, Model: "fixture"} }
			var id string
			prompt := func(text string) obj {
				t.Helper()
				opts := editorOptions(store, "full-access", true, "", nil, nil, "gateway", "gateway", []string{"gateway"}, factory, editorLaunch{modelOverride: true})
				var replay []string
				call, stop := openEditorTest(t, opts, &replay)
				defer stop()
				call("initialize", obj{"protocolVersion": 1})
				if id == "" {
					created := call("session/new", obj{"cwd": root})
					if created["error"] != nil {
						t.Fatal(created)
					}
					id = created["result"].(obj)["sessionId"].(string)
				} else {
					loaded := call("session/load", obj{"cwd": root, "sessionId": id})
					if loaded["error"] != nil || len(replay) != 0 {
						t.Fatalf("load error %v, replay %q", loaded["error"], replay)
					}
				}
				return call("session/prompt", obj{"sessionId": id, "prompt": []obj{{"type": "text", "text": text}}})
			}
			failed := prompt("This prompt fails.")
			if tc.rpcError {
				if failed["error"] == nil || failed["result"] != nil {
					t.Errorf("expected RPC error, got %v", failed)
				}
			} else if result, _ := failed["result"].(obj); result["stopReason"] != "refusal" {
				t.Errorf("expected refusal, got %v", failed)
			}
			nextReply := prompt("Next question.")
			if result, _ := nextReply["result"].(obj); result["stopReason"] != "end_turn" {
				t.Fatal(nextReply)
			}
			if len(requests) != tc.attempts+1 {
				t.Fatalf("got %d requests, want %d", len(requests), tc.attempts+1)
			}
			for _, attempt := range requests[:tc.attempts] {
				if !strings.Contains(attempt, "This prompt fails.") {
					t.Error("missing first prompt")
				}
			}
			next := requests[tc.attempts]
			if !strings.Contains(next, "Next question.") || strings.Contains(next, "This prompt fails.") || strings.Contains(next, "search_open") {
				t.Error("unexpected history after rejection")
			}
		})
	}
}
