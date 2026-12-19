package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

type gatewayTurnFixture struct{ turns int }

func (f *gatewayTurnFixture) RoundTrip(r *http.Request) (*http.Response, error) {
	host := "localhost:8196"
	if os.Getenv("GX_TEST_DEFAULT_GATEWAY") == "1" {
		host = "ai-gateway.vercel.sh"
		if r.URL.Scheme != "https" {
			return nil, errors.New("expected HTTPS for default gateway")
		}
	}
	if r.URL.Host != host || r.Header.Get("Authorization") != "Bearer own-key" {
		return nil, errors.New("incorrect gateway endpoint or credential")
	}
	if r.URL.Path == "/coding-agent/v1/credits" {
		if marker := os.Getenv("GX_TEST_CHECKED_CREDITS"); marker != "" {
			if err := os.WriteFile(marker, nil, 0600); err != nil {
				return nil, err
			}
		}
		credits := os.Getenv("GX_TEST_CREDITS")
		if credits == "" {
			return nil, errors.New("unexpected credits lookup")
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(credits))}, nil
	}
	if log := os.Getenv("GX_TEST_IMAGE_REQUEST_LOG"); log != "" {
		f, err := os.OpenFile(log, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0600)
		if err != nil {
			return nil, err
		}
		fmt.Fprintln(f, r.URL.Path)
		if r.Method == http.MethodPost {
			raw, err := io.ReadAll(r.Body)
			if err != nil {
				f.Close()
				return nil, err
			}
			fmt.Fprintln(f, string(raw))
			r.Body = io.NopCloser(strings.NewReader(string(raw)))
		}
		f.Close()
	}
	if r.URL.Path == "/coding-agent/v1/models" {
		switch os.Getenv("GX_TEST_MARKED_CATALOG") {
		case "vision":
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"data":[{"id":"fixture","tags":["vision"]}]}`))}, nil
		case "503":
			return &http.Response{StatusCode: 503, Body: io.NopCloser(strings.NewReader("catalog unavailable"))}, nil
		}
		if os.Getenv("GX_TEST_MARKED_CATALOG") == "offline" {
			return nil, errors.New("catalog offline")
		}
		if os.Getenv("GX_TEST_MARKED_CATALOG") == "1" {
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"data":[{"id":"some-covered-model","token_pass":true}]}`))}, nil
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"data":[{"id":"fixture","tags":["tool-use","reasoning"],"reasoning_options":[{"type":"effort","values":["low","high"]}],"fast_options":[{"type":"toggle"}]}]}`))}, nil
	}
	want := os.Getenv("GX_TEST_EXPECT_MODEL")
	if want == "" {
		want = "fixture"
	}
	if r.Method != "POST" || r.URL.Path != "/v4/ai/language-model" || r.Header.Get("ai-language-model-id") != want || r.Header.Get("ai-language-model-streaming") != "true" || r.Header.Get("ai-language-model-specification-version") != "4" {
		return nil, errors.New("incorrect gateway stream request")
	}
	if os.Getenv("GX_TEST_GATEWAY_SOCKET_ERROR") != "" {
		return nil, os.NewSyscallError("socket", syscall.EPERM)
	}
	if mode := os.Getenv("GX_TEST_GARBLED_STREAM"); mode != "" {
		f.turns++
		if mode == "always" || f.turns == 1 {
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader("data: {broken\n\n"))}, nil
		}
	}
	if denial := os.Getenv("GX_TEST_GATEWAY_FORBIDDEN"); denial != "" {
		return &http.Response{StatusCode: 403, Body: io.NopCloser(strings.NewReader(denial))}, nil
	}
	if marker := os.Getenv("GX_TEST_HELD_REQUEST"); marker != "" {
		if err := os.WriteFile(marker, nil, 0600); err != nil {
			return nil, err
		}
		<-r.Context().Done()
		return nil, r.Context().Err()
	}
	if reply := os.Getenv("GX_TEST_FINAL_REPLY"); reply != "" {
		data, _ := json.Marshal(map[string]string{"type": "text-delta", "id": "answer", "delta": reply})
		prefix := os.Getenv("GX_TEST_GATEWAY_STREAM_PREFIX")
		if prefix == "large-comment" {
			prefix = strings.Repeat(":", 5<<20) + "\n"
		} else if prefix == "oversized-line" {
			prefix = strings.Repeat(":", (32<<20)+1) + "\n"
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(prefix + "data: " + string(data) + "\n\ndata: " + `{"type":"finish","finishReason":{"unified":"stop"}}` + "\n\n"))}, nil
	}
	var req struct {
		Reasoning       string
		ProviderOptions struct {
			Gateway struct {
				Only, Order []string
				Speed       string
			}
		}
		Prompt []struct {
			Role    string
			Content json.RawMessage
		}
		Tools []struct {
			Name        string
			InputSchema map[string]any
		}
		ToolChoice struct{ Type string }
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		return nil, err
	}
	if v := os.Getenv("GX_TEST_EFFORT_SPEED"); v != "" && req.Reasoning+"/"+req.ProviderOptions.Gateway.Speed != v {
		return nil, fmt.Errorf("gateway received reasoning %q and speed %q, expected %s", req.Reasoning, req.ProviderOptions.Gateway.Speed, v)
	}
	if expected, ok := os.LookupEnv("GX_TEST_ROUTE"); ok {
		route := req.ProviderOptions.Gateway
		got := ""
		if route.Order != nil {
			got = "order:" + strings.Join(route.Order, ",")
		}
		if route.Only != nil {
			got += "only:" + strings.Join(route.Only, ",")
		}
		if got != expected {
			return nil, fmt.Errorf("request routing %q, expected %q", got, expected)
		}
	}
	hasRead := false
	for _, tool := range req.Tools {
		if tool.Name == "read_file" && tool.InputSchema["type"] == "object" {
			hasRead = true
		}
	}
	if !hasRead || req.ToolChoice.Type != "auto" || len(req.Prompt) == 0 {
		return nil, errors.New("missing prompt or tool definition")
	}
	f.turns++
	last := req.Prompt[len(req.Prompt)-1]
	var events []string
	switch f.turns {
	case 1:
		if last.Role != "user" {
			return nil, errors.New("expected opening prompt")
		}
		events = []string{`{"type":"tool-call","toolCallId":"read-1","toolName":"read_file","input":{"path":"sample.txt"}}`, `{"type":"finish","finishReason":{"unified":"tool-calls"}}`}
	case 2:
		if last.Role != "tool" || !strings.Contains(string(last.Content), "gateway fixture contents") || !strings.Contains(string(last.Content), `"toolName":"read_file"`) || !strings.Contains(string(last.Content), `"toolCallId":"read-1"`) {

			return nil, errors.New("missing bound tool result")
		}
		events = []string{`{"type":"response-metadata","id":"g-final","modelId":"fixture"}`, `{"type":"text-delta","id":"a","delta":"File read."}`, `{"type":"finish","finishReason":{"unified":"stop"},"providerMetadata":{"gateway":{"routing":{"resolvedProvider":"other","finalProvider":"token-pass"}}},"usage":{"inputTokens":{"total":7},"outputTokens":{"total":3}}}`}
	default:
		return nil, errors.New("unexpected extra turn")
	}
	return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader("data: " + strings.Join(events, "\n\ndata: ") + "\n\n"))}, nil
}

func TestGatewayAskToolTurn(t *testing.T) {
	repo := t.TempDir()
	if err := os.Mkdir(filepath.Join(repo, ".git"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "sample.txt"), []byte("gateway fixture contents"), 0600); err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	if err := os.WriteFile(filepath.Join(repo, ".gx.json"), []byte(`{"provider_order":["project"],"provider_strict":true}`), 0600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		settings, envOrder, envStrict, want string
		flags                               []string
	}{
		{`{}`, "", "", "only:project", nil},
		{`{}`, "", "", "order:project", []string{"--config", "provider_strict=off", "--config", "effort=low", "--config", "effort=high", "--config", "fast_mode=on"}},
		{`{}`, "", "true", "only:project", []string{"--config", "provider_strict=off", "--effort", "low", "--no-fast", "--config", "effort=high", "--config", "fast_mode=on"}},
		{`{"provider_order":["global"]}`, "", "", "only:global", nil},
		{`{"provider_order":["global"],"workspaces":{ROOT:{"provider_order":[]}}}`, "", "", "", nil},
		{`{"workspaces":{ROOT:{"provider_order":["local"],"provider_strict":false}}}`, "bad slug", "bad", "order:local", nil},
		{`{"provider_order":["global"]}`, "env", "off", "order:env", nil},
		{`{}`, "env", "on", "order:env", []string{"--no-provider-strict"}},
		{`{}`, "env", "on", "only:azure,openai", []string{"--provider-order", "azure,openai", "--provider-strict"}},
	} {
		dir, err := filepath.EvalSymlinks(repo)
		if err != nil {
			t.Fatal(err)
		}
		path, _ := json.Marshal(dir)
		if err = os.WriteFile(filepath.Join(home, "settings.json"), []byte(strings.ReplaceAll(tc.settings, "ROOT", string(path))), 0600); err != nil {
			t.Fatal(err)
		}
		args := append([]string{"-test.run=^TestAskProcess$", "--", "-provider", "gateway", "-model", "fixture", "ask", "--no-save", "--json"}, tc.flags...)
		cmd := exec.Command(os.Args[0], append(args, "Read sample.txt.")...)
		cmd.Dir = repo
		cmd.Env = append(os.Environ(), "GX_HOME="+home, "GX_ASK_CHILD=1", "GX_GATEWAY_TURN_FIXTURE=1", "GX_TEST_ROUTE="+tc.want, "GX_PROVIDER_ORDER="+tc.envOrder, "GX_PROVIDER_STRICT="+tc.envStrict, "GX_GATEWAY_BASE_URL=http://localhost:8196", "AI_GATEWAY_API_KEY=own-key", "VERCEL_OIDC_TOKEN=", "GX_API_KEY=unrelated", "GX_MODE=full-access")
		if strings.Contains(strings.Join(tc.flags, " "), "fast_mode=on") {
			expect := "high/fast"
			if tc.envStrict != "" {
				expect = "low/"
			}
			cmd.Env = append(cmd.Env, "GX_TEST_EFFORT_SPEED="+expect)
		}
		raw, err := cmd.Output()
		var result askResult
		if err != nil || json.Unmarshal(raw, &result) != nil || result.Final != "File read." || result.Resolved == nil || *result.Resolved != "token-pass" || len(result.Calls) != 1 || result.Usage.Input == nil || *result.Usage.Input != 7 {
			t.Fatal(tc, string(raw), err)
		}
	}
}

func TestGatewayStartModelAndResume(t *testing.T) {
	const pass = "deepseek/deepseek-v4.1-flash"
	const standard = "google/gemini-4-neon"
	for _, tc := range []struct{ name, credits, model, explicit string }{
		{"active", `{"token_pass":{"remaining":"0"}}`, pass, ""},
		{"no-pass", `{"token_pass":null}`, standard, ""},
		{"catalog-only", `{}`, pass, ""},
		{"lookup-failed", "", standard, ""},
		{"explicit", `{"token_pass":{}}`, "my-model", "my-model"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo, store := t.TempDir(), t.TempDir()
			if err := os.Mkdir(filepath.Join(repo, ".git"), 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(store, "settings.json"), []byte(`{"provider":"gateway"}`), 0600); err != nil {
				t.Fatal(err)
			}
			run := func(resume, want string, pin bool) string {
				flags := []string{"-test.run=^TestAskProcess$", "--"}
				if pin {
					flags = append(flags, "--provider", "gateway")
				}
				if tc.explicit != "" && resume == "" {
					flags = append(flags, "-model", tc.explicit)
				}
				flags = append(flags, "ask", "--json")
				marker := filepath.Join(t.TempDir(), "credits")
				marked := "1"
				if tc.name == "lookup-failed" {
					marked = "offline"
				}
				credits := tc.credits
				if resume != "" {
					flags = append(flags, "--resume", resume)
					credits = `{"token_pass":null}`
				}
				flags = append(flags, "say hello")
				cmd := exec.Command(os.Args[0], flags...)
				cmd.Dir = repo
				cmd.Env = append(os.Environ(), "GX_HOME="+store, "GX_MODEL=", "GX_PROVIDER=", "GX_ASK_CHILD=1", "GX_GATEWAY_TURN_FIXTURE=1", "GX_GATEWAY_BASE_URL=http://localhost:8196", "AI_GATEWAY_API_KEY=own-key", "VERCEL_OIDC_TOKEN=", "GX_TEST_MARKED_CATALOG="+marked, "GX_TEST_CHECKED_CREDITS="+marker, "GX_TEST_CREDITS="+credits, "GX_TEST_EXPECT_MODEL="+want, "GX_TEST_FINAL_REPLY=hello")
				raw, err := cmd.Output()
				var result askResult
				if err != nil || json.Unmarshal(raw, &result) != nil || result.Model != want || result.Final != "hello" || result.Session == "" {
					t.Fatalf("%s: %v", raw, err)
				}
				_, err = os.Stat(marker)
				if err != nil {
					t.Fatal("missing credits refresh", err)
				}
				return result.Session
			}
			id := run("", tc.model, true)
			if got := run(id, standard, false); got != id {
				t.Fatalf("resumed %s, want %s", got, id)
			}
			if got := run(id, standard, true); got != id {
				t.Fatalf("resumed %s, want %s", got, id)
			}
			run(id, standard, false)
		})
	}
}

func TestGatewayUnexpectedSocketStopsAfterThreeAttempts(t *testing.T) {
	cmd := exec.Command(os.Args[0], "-test.run=^TestAskProcess$", "--", "ask", "--provider", "gateway", "--model", "fixture", "--no-save", "--json", "hello")
	cmd.Dir = t.TempDir()
	cmd.Env = append(os.Environ(), "GX_HOME="+t.TempDir(), "GX_ASK_CHILD=1", "GX_GATEWAY_TURN_FIXTURE=1", "GX_GATEWAY_BASE_URL=http://localhost:8196", "AI_GATEWAY_API_KEY=own-key", "VERCEL_OIDC_TOKEN=", "GX_TEST_CREDITS={}", "GX_TEST_GATEWAY_SOCKET_ERROR=1")
	raw, err := cmd.Output()
	var result askResult
	if err == nil || cmd.ProcessState.ExitCode() != 1 || json.Unmarshal(raw, &result) != nil || result.Error != "Unexpected" || result.Recovery == nil {
		t.Fatalf("exit %v, result %s", err, raw)
	}
	recovery := result.Recovery
	if recovery.Attempt != 3 || recovery.State != "failed" || recovery.Cause != "dropped" || !strings.Contains(recovery.Message, "stopped after 3 attempts") || len(result.Notices) != 5 || result.Notices[4].Text != recovery.Message {
		t.Fatalf("recovery %+v, notices %+v", recovery, result.Notices)
	}
}

func TestGatewayUnreadableStream(t *testing.T) {
	for _, mode := range []string{"always", "once"} {
		t.Run(mode, func(t *testing.T) {
			log := filepath.Join(t.TempDir(), "requests")
			cmd := exec.Command(os.Args[0], "-test.run=^TestAskProcess$", "--", "ask", "--provider", "gateway", "--model", "fixture", "--no-save", "--json", "hello")
			cmd.Dir = t.TempDir()
			cmd.Env = append(os.Environ(), "GX_HOME="+t.TempDir(), "GX_ASK_CHILD=1", "GX_GATEWAY_TURN_FIXTURE=1", "GX_GATEWAY_BASE_URL=http://localhost:8196", "AI_GATEWAY_API_KEY=own-key", "VERCEL_OIDC_TOKEN=", "GX_TEST_CREDITS={}", "GX_TEST_IMAGE_REQUEST_LOG="+log, "GX_TEST_FINAL_REPLY=recovered", "GX_TEST_GARBLED_STREAM="+mode)
			out, err := cmd.Output()
			var r askResult
			if json.Unmarshal(out, &r) != nil {
				t.Fatal(err, string(out))
			}
			raw, readErr := os.ReadFile(log)
			if readErr != nil {
				t.Fatal(readErr)
			}
			// The title request shares the endpoint. Only the turn requests include tools.
			n := 0
			for _, line := range strings.Split(string(raw), "\n") {
				var request struct{ Tools []json.RawMessage }
				if json.Unmarshal([]byte(line), &request) == nil && len(request.Tools) > 0 {
					n++
				}
			}
			if mode == "once" {
				if err != nil || n != 2 || r.Final != "recovered" {
					t.Fatal(n, err, string(out))
				}
			} else if err == nil || n != 3 || cmd.ProcessState.ExitCode() != 1 || r.Error != "MalformedGatewaySseEvent" || r.Recovery == nil || r.Recovery.Message != "⚠ Network interrupted · unreadable reply · stopped after 3 attempts" {
				t.Fatal(n, err, string(out))
			}
		})
	}
}

func TestGatewayStreamEventValidation(t *testing.T) {
	for _, tc := range []struct{ name, prefix, trace string }{
		{"duplicate", "data: " + `{"type":"start","metadata":{"key":0,"key":1}}` + "\n\n", "event type=duplicate_key"},
		{"depth", "data: " + strings.Repeat("[", 65) + strings.Repeat("]", 65) + "\n\n", "event type=too_deep"},
		{"ignored", "data: 12\n\ndata: [1]\n\ndata: null\n\ndata: " + `{"type":22}` + "\n\ndata: " + strings.Repeat("[", 64) + strings.Repeat("]", 64) + "\n\n", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, structured := range []bool{false, true} {
				tracePath := filepath.Join(t.TempDir(), "trace")
				args := []string{"-test.run=^TestAskProcess$", "--", "ask", "--provider", "gateway", "--model", "fixture", "--no-save"}
				if structured {
					args = append(args, "--json")
				}
				cmd := exec.Command(os.Args[0], append(args, "hello")...)
				cmd.Dir = t.TempDir()
				cmd.Env = append(os.Environ(), "GX_HOME="+t.TempDir(), "GX_ASK_CHILD=1", "GX_GATEWAY_TURN_FIXTURE=1", "GX_GATEWAY_BASE_URL=http://localhost:8196", "AI_GATEWAY_API_KEY=own-key", "VERCEL_OIDC_TOKEN=", "GX_TEST_CREDITS={}", "GX_TRACE_LOG="+tracePath, "GX_TEST_GATEWAY_STREAM_PREFIX="+tc.prefix, "GX_TEST_FINAL_REPLY=recovered")
				var stderr strings.Builder
				cmd.Stderr = &stderr
				out, err := cmd.Output()
				if tc.trace == "" {
					if err != nil || !strings.Contains(string(out), "recovered") {
						t.Fatal(err, string(out), stderr.String())
					}
					continue
				}
				if err == nil || cmd.ProcessState.ExitCode() != 1 {
					t.Fatal(err, string(out), stderr.String())
				}
				if structured {
					var r askResult
					if json.Unmarshal(out, &r) != nil || r.Error != "InvalidGatewaySseEvent" || r.Recovery != nil || stderr.Len() != 0 {
						t.Fatal(string(out), stderr.String())
					}
				} else if stderr.String() != "gx: unreadable reply\n" {
					t.Fatal(stderr.String())
				}
				trace, err := os.ReadFile(tracePath)
				if err != nil || strings.Count(string(trace), tc.trace) != 1 || !strings.Contains(string(trace), "[core] command error err=InvalidGatewaySseEvent") {
					t.Fatal(err, string(trace))
				}
			}
		})
	}
}

func TestGatewayStreamSizeLimit(t *testing.T) {
	for _, mode := range []string{"large-comment", "oversized-line"} {
		cmd := exec.Command(os.Args[0], "-test.run=^TestAskProcess$", "--", "ask", "--provider", "gateway", "--model", "fixture", "--no-save", "--json", "hello")
		cmd.Dir = t.TempDir()
		cmd.Env = append(os.Environ(), "GX_HOME="+t.TempDir(), "GX_ASK_CHILD=1", "GX_GATEWAY_TURN_FIXTURE=1", "GX_GATEWAY_BASE_URL=http://localhost:8196", "AI_GATEWAY_API_KEY=own-key", "VERCEL_OIDC_TOKEN=", "GX_TEST_CREDITS={}", "GX_TEST_GATEWAY_STREAM_PREFIX="+mode, "GX_TEST_FINAL_REPLY=done")
		out, err := cmd.Output()
		var r askResult
		if json.Unmarshal(out, &r) != nil {
			t.Fatal(err, string(out))
		}
		if mode == "large-comment" {
			if err != nil || r.Final != "done" {
				t.Fatal(err, string(out))
			}
		} else if err == nil || r.Exit != 1 || r.Recovery != nil || r.Error != "GatewaySseEventTooLarge" {
			t.Fatal(err, string(out))
		}
	}
}

func TestGatewayForbiddenAsk(t *testing.T) {
	for _, tc := range []struct {
		message, hint string
		noPass        bool
	}{
		{"Your Vercel Token Pass credits are used up until the next billing cycle.", "next billing period", false},
		{"This API key is scoped to Vercel Token Pass.", "/model at standard speed", false},
		{"This model requires an active Vercel Token Pass.", "Token Pass subscription", true},
		{"This provider is restricted.", "This provider is restricted.", false},
	} {
		t.Run(tc.message, func(t *testing.T) {
			root := t.TempDir()
			raw, _ := json.Marshal(map[string]any{"error": map[string]string{"message": tc.message, "type": "no_providers_available"}})
			cmd := exec.Command(os.Args[0], "-test.run=^TestAskProcess$", "--", "-provider", "gateway", "-model", "fixture", "ask", "--json", "say hello")
			cmd.Dir = t.TempDir()
			cmd.Env = append(os.Environ(), "GX_HOME="+root, "GX_ASK_CHILD=1", "GX_GATEWAY_TURN_FIXTURE=1", "GX_GATEWAY_BASE_URL=http://localhost:8196", "AI_GATEWAY_API_KEY=own-key", "VERCEL_OIDC_TOKEN=", "GX_TEST_CREDITS={}", "GX_TEST_GATEWAY_FORBIDDEN="+string(raw))
			var diagnostic strings.Builder
			cmd.Stderr = &diagnostic
			out, err := cmd.Output()
			var result askResult
			if err == nil || json.Unmarshal(out, &result) != nil || result.Error != "RequestFailed" || !strings.Contains(diagnostic.String(), "HTTP 403 · no_providers_available") || !strings.Contains(diagnostic.String(), tc.hint) {
				t.Fatal(string(out), err)
			}
			saved, err := os.ReadFile(filepath.Join(root, "token-pass.json"))
			if tc.noPass {
				if err != nil || !strings.Contains(string(saved), "no_pass") {
					t.Fatal(string(saved), err)
				}
			} else if !os.IsNotExist(err) {
				t.Fatal("unexpected pass update", string(saved), err)
			}
		})
	}
}

func TestGatewayCatalogFailureWithImages(t *testing.T) {
	repo, home := t.TempDir(), t.TempDir()
	if err := os.WriteFile(filepath.Join(repo, "pixel.png"), []byte(decodedPixel(pngPixel)), 0600); err != nil {
		t.Fatal(err)
	}
	run := func(catalog string, flags ...string) (askResult, string, string) {
		t.Helper()
		log := filepath.Join(t.TempDir(), "requests")
		args := []string{"-test.run=^TestAskProcess$", "--", "-provider", "gateway", "-model", "fixture", "ask", "--json"}
		args = append(args, flags...)
		cmd := exec.Command(os.Args[0], append(args, "inspect")...)
		cmd.Dir = repo
		cmd.Env = append(os.Environ(), "GX_HOME="+home, "GX_ASK_CHILD=1", "GX_GATEWAY_TURN_FIXTURE=1", "GX_GATEWAY_BASE_URL=http://localhost:8196", "AI_GATEWAY_API_KEY=own-key", "GX_TEST_MARKED_CATALOG="+catalog, "GX_TEST_IMAGE_REQUEST_LOG="+log, "GX_TEST_FINAL_REPLY=hello")
		var stderr strings.Builder
		cmd.Stderr = &stderr
		out, err := cmd.Output()
		var result askResult
		if json.Unmarshal(out, &result) != nil || cmd.ProcessState.ExitCode() != result.Exit {
			t.Fatalf("exit=%v stdout=%s stderr=%s", err, out, stderr.String())
		}
		requests, err := os.ReadFile(log)
		if err != nil {
			t.Fatal(err)
		}
		if n := strings.Count(string(requests), "/coding-agent/v1/models\n"); n != 1 {
			t.Errorf("catalog=%s requests=%s", catalog, requests)
		}
		return result, stderr.String(), string(requests)
	}
	for _, failure := range []string{"offline", "503"} {
		r, diag, requests := run(failure, "--image", "pixel.png", "--no-save")
		expected := ""
		if failure == "offline" {
			expected = "gx couldn't connect to AI Gateway to load the model catalog, so it couldn't confirm that this model accepts images. Check your network connection or firewall.\n"
		}
		if r.Error != "ModelImageCapabilityUnavailable" || diag != expected || strings.Contains(requests, "/v4/ai/language-model") {
			t.Errorf("attached: %s %q %s", r.Error, diag, requests)
		}
	}
	first, _, _ := run("vision", "--image", "pixel.png")
	if first.Final != "hello" || first.Session == "" {
		t.Fatal(first)
	}
	for _, failure := range []string{"offline", "503"} {
		r, diag, requests := run(failure, "--resume", first.Session, "--fast")
		if strings.Contains(requests, pngPixel) || !strings.Contains(requests, "Image #1 was not sent with this request") || strings.Contains(requests, `"speed":"fast"`) {
			t.Errorf("incorrect outgoing request: %s", requests)
		}
		if r.Final != "hello" || strings.Count(diag, "aren't reaching the model") != 1 || !strings.Contains(diag, "fast mode is off") && !strings.Contains(diag, "Fast mode is unavailable") {
			t.Errorf("resumed: %s %q", r.Final, diag)
		}
	}
}

func TestAskGatewayOriginWarning(t *testing.T) {
	for _, tc := range []struct{ raw, shown string }{
		{"https://example.com/v1", "https://example.com/v1"},
		{"http://user:pa/ss@127.0.0.1:8080", "http://[redacted]@127.0.0.1:8080"},
		{"user:SECRET_ALPHA@example.com/v1?cb=https://other.com", "[redacted]@example.com/v1?[redacted]"},
		{"http://localhost:8196/v1\r\nX-Injected: 1", `http://localhost:8196/v1\x0d\x0aX-Injected: 1`},
		{"http://localhost:8196", ""},
		{"", ""},
	} {
		cmd := exec.Command(os.Args[0], "-test.run=^TestAskProcess$", "--", "ask", "--provider", "gateway", "--model", "fixture", "--json", "--no-save", "Say hello.")
		cmd.Dir = t.TempDir()
		cmd.Env = append(os.Environ(), "https_proxy=socks5://proxy.test:1080", "GX_HOME="+t.TempDir(), "GX_ASK_CHILD=1", "GX_GATEWAY_TURN_FIXTURE=1", "GX_GATEWAY_BASE_URL="+tc.raw, "AI_GATEWAY_API_KEY=own-key", "VERCEL_OIDC_TOKEN=", "GX_TEST_CREDITS={}", "GX_TEST_FINAL_REPLY=hello")
		if tc.raw != "http://localhost:8196" {
			cmd.Env = append(cmd.Env, "GX_TEST_DEFAULT_GATEWAY=1")
		}
		var stderr strings.Builder
		cmd.Stderr = &stderr
		out, err := cmd.Output()
		var result askResult
		if err != nil || json.Unmarshal(out, &result) != nil || result.Final != "hello" {
			t.Fatalf("%q: %v %s %s", tc.raw, err, out, stderr.String())
		}
		if strings.Count(stderr.String(), "gx ask: warning: https_proxy names a socks5 proxy") != 1 {
			t.Fatal(stderr.String())
		}
		var warnings []string
		for _, line := range strings.Split(stderr.String(), "\n") {
			if strings.Contains(line, "GX_GATEWAY_BASE_URL=") {
				warnings = append(warnings, line)
			}
		}
		if tc.shown == "" && len(warnings) != 0 || tc.shown != "" && (len(warnings) != 1 || !strings.HasPrefix(warnings[0], "gx ask: warning: GX_GATEWAY_BASE_URL="+tc.shown+" is ignored:")) || strings.ContainsAny(stderr.String(), "\r") || strings.Contains(stderr.String(), "SECRET_ALPHA") || strings.Contains(stderr.String(), "pa/ss") {
			t.Errorf("%q: stderr %q", tc.raw, stderr.String())
		}
	}
}

func TestGatewayWarningSurfaces(t *testing.T) {
	const raw = "https://user:password@example.com/v1?token=secret"
	const warning = "GX_GATEWAY_BASE_URL=https://[redacted]@example.com/v1?[redacted] is ignored: it is not an http:// address"
	for _, args := range [][]string{{"status"}, {"status", "--json"}, {"doctor", "--json"}, {"models", "--json"}, {}} {
		t.Run(strings.Join(args, "_"), func(t *testing.T) {
			cmd := exec.Command(os.Args[0], append([]string{"-test.run=^TestAskProcess$", "--"}, args...)...)
			cmd.Dir = t.TempDir()
			cmd.Stdin = strings.NewReader("/quit\n")
			cmd.Env = append(os.Environ(), "https_proxy=socks5://proxy-user:proxy-secret@proxy.test:1080", "GX_HOME="+t.TempDir(), "GX_ASK_CHILD=1", "GX_GATEWAY_TURN_FIXTURE=1", "GX_TEST_DEFAULT_GATEWAY=1", "GX_PROVIDER=gateway", "GX_MODEL=fixture", "GX_GATEWAY_BASE_URL="+raw, "AI_GATEWAY_API_KEY=own-key", "VERCEL_OIDC_TOKEN=", "GX_TEST_CREDITS={}", "GX_TEST_SKIP_ONBOARDING=1")
			var stderr strings.Builder
			cmd.Stderr = &stderr
			out, err := cmd.Output()
			all := string(out) + stderr.String()
			if strings.Contains(all, "proxy-secret") || strings.Count(all, "https_proxy names a socks5 proxy") != 1 || strings.Index(all, "https_proxy names") > strings.Index(all, "GX_GATEWAY_BASE_URL=") {
				t.Fatal("expected a single redacted proxy warning before the Gateway warning")
			}
			if strings.Contains(all, "user:password") || strings.Contains(all, "token=secret") || strings.Count(all, "GX_GATEWAY_BASE_URL=") != 1 {
				t.Fatalf("unexpected output %.500s", all)
			}
			if len(args) == 2 && !json.Valid(out) {
				t.Fatalf("invalid JSON %.300s", out)
			}
			if len(args) > 0 && args[0] == "doctor" {
				var report diagnosis
				if json.Unmarshal(out, &report) != nil || report.Warnings < 1 {
					t.Fatal("missing doctor warning")
				}
				for _, check := range report.Checks {
					if check.Name == "env" && check.Status == "warn" && strings.HasPrefix(check.Detail, warning) && strings.Contains(check.Fix, "unset") {
						return
					}
				}
				t.Fatal("missing environment check or fix")
			}
			if err != nil || !strings.Contains(stderr.String(), "gx: warning: "+warning) {
				t.Fatalf("%v: %.400s", err, all)
			}
		})
	}
}
