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
	"slices"
	"strings"
	"testing"
	"time"

	"gx/internal/gateway"
	"gx/internal/provider"
)

type catalogFixture struct{}

func (catalogFixture) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.Host == "cli-chat-proxy.grok.com" {
		if r.URL.Path != "/v1/models" || r.Header.Get("Authorization") != "Bearer fixture-token" {
			return nil, fmt.Errorf("unexpected Grok catalog request")
		}
		body := `{"data":[{"model":"grok-fixture","api_backend":"responses","context_window":42,"supports_reasoning_effort":false,"reasoning_efforts":[]}]}`
		status := 200
		switch os.Getenv("GX_CATALOG_RESPONSE") {
		case "empty":
			body = `{"data":[]}`
		case "unavailable":
			status = 503
		case "offline":
			return nil, fmt.Errorf("fixture offline")
		}
		return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body)), Header: http.Header{}}, nil
	}
	if r.URL.Host == "model-list.invalid" {
		if r.Method != "GET" || r.URL.Path != "/v1/models" {
			return nil, fmt.Errorf("unexpected model list request")
		}
		status, body := 200, ""
		switch os.Getenv("GX_CATALOG_RESPONSE") {
		case "mixed":
			body = `[{"id":"server-b"},{"id":"declared"},7,{"id":" server "},{"id":null},{"id":"server-a"},{"id":"server-b"}]`
		case "empty":
			body = `{"data":[null,{},{"id":7}]}`
		case "offline":
			return nil, fmt.Errorf("fixture offline")
		case "forbidden":
			status = 403
		case "rate-limited":
			status = 429
		case "not-found":
			status = 404
		case "refused":
			status = 401
		case "unavailable":
			status = 503
		case "malformed":
			body = `{"data":null}`
		case "timeout":
			<-r.Context().Done()
			return nil, r.Context().Err()
		default:
			return nil, fmt.Errorf("unexpected model list request")
		}
		return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body)), Header: http.Header{}}, nil
	}
	if r.URL.Path == "/coding-agent/v1/models" {
		if r.URL.Host != "localhost:9876" || r.Method != "GET" {
			return nil, fmt.Errorf("unexpected gateway origin or method")
		}
		status := 200
		body := `{"data":[{"id":"unused","type":"embedding"},{"id":"google/gemini-4-hydrogen","tags":["tool-use"]},{"id":"openai/astra","name":" Astra ","reasoning_options":[{"type":"effort","values":["auto","low","high"]}],"owned_by":"openai","pricing":{"service_tiers":{"priority":{},"ultrafast":{"input":"1","output":2}}}},{"id":"google/gemini-4-neon","tags":["tool-use"]}]}`
		switch r.Header.Get("Authorization") {
		case "Bearer rejected":
			status = 403
		case "Bearer unavailable":
			status = 503
		case "Bearer malformed":
			body = `{"data":null}`
		case "Bearer accepted", "":
		default:
			return nil, fmt.Errorf("unrelated credential sent")
		}
		return &http.Response{StatusCode: status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body))}, nil
	}
	if r.URL.Path == "/v1/responses" {
		var req struct {
			Reasoning   *struct{ Effort string }
			ServiceTier string `json:"service_tier"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			return nil, err
		}
		effort := "default"
		if req.Reasoning != nil {
			effort = req.Reasoning.Effort
		}
		if req.ServiceTier != "" {
			effort += " " + req.ServiceTier
		}
		body := fmt.Sprintf(`data: {"type":"response.completed","response":{"status":"completed","output":[{"type":"message","content":[{"type":"output_text","text":%q}]}]}}`, effort) + "\n\n"
		return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body))}, nil
	}
	if r.URL.Path == "/v1/chat/completions" {
		var req struct {
			Model    string
			Messages []struct{ Content string }
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			return nil, err
		}
		if len(req.Messages) == 0 {
			return nil, fmt.Errorf("empty history")
		}
		reply := req.Model
		if req.Model == "local-model" {
			found := false
			for _, m := range req.Messages {
				if m.Content == "first prompt" {
					found = true
				}
			}
			if !found {
				return nil, fmt.Errorf("lost prior prompt")
			}
		}
		body := fmt.Sprintf("data: {\"choices\":[{\"delta\":{\"content\":%q},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n", "answered by "+reply)
		return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body))}, nil
	}
	if r.Method != "GET" || r.URL.Path != "/v1/models" || r.Header.Get("Authorization") != "Bearer fixture" || r.Header.Get("Accept") != "application/json" {
		return nil, fmt.Errorf("unexpected catalog request")
	}
	body := `{"data":[{"id":"local-model"}]}`
	if r.URL.Query().Has("client_version") {
		if r.URL.Query().Get("client_version") != "0.172.0" {
			return nil, fmt.Errorf("missing catalog client version")
		}
		body = `{"models":[{"slug":"hidden","visibility":"hide","supported_in_api":true},{"slug":"disabled","visibility":"list","supported_in_api":false},{"slug":"test-model","visibility":"list","supported_in_api":true,"supported_reasoning_levels":[{"effort":"low"},{"effort":"high"}],"additional_speed_tiers":["fast"]},{"slug":"gpt-5.6-luna","visibility":"list","supported_in_api":true},{"slug":"medium-model","visibility":"list","supported_in_api":true,"supported_reasoning_levels":[{"effort":"low"},{"effort":"medium"}]}]}`
	}
	return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body)), Header: http.Header{}}, nil
}

func TestModelsCLI(t *testing.T) {
	for _, protocol := range []string{"chat", "codex"} {
		t.Run(protocol, func(t *testing.T) {
			profile := filepath.Join(t.TempDir(), "gx")
			cmd := exec.Command(os.Args[0], "-test.run=^TestAskProcess$", "--", "models", "ls", "--json")
			cmd.Env = append(os.Environ(), "GX_ASK_CHILD=1", "GX_MODELS_FIXTURE=1", "GX_PROVIDER="+protocol, "GX_MODEL=test-model", "GX_API_KEY=fixture", "GX_BASE_URL=http://fixture/v1", "GX_HOME="+profile)
			raw, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatal(err, string(raw))
			}
			var result struct {
				Kind   string
				Count  int
				IDs    []string
				Models []provider.CatalogModel
			}
			if err = json.Unmarshal(raw, &result); err != nil {
				t.Fatal(err, string(raw))
			}
			want := []string{"local-model"}
			if protocol == "codex" {
				want = []string{"test-model", "gpt-5.6-luna", "medium-model"}
			}
			if result.Kind != "models" || result.Count != len(want) || !slices.Equal(result.IDs, want) || len(result.Models) != len(want) {
				t.Fatal(string(raw))
			}
			if protocol == "codex" && (result.Models[0].Capabilities != nil || result.Models[0].Source != "Codex subscription") {
				t.Fatal(string(raw))
			}
			if _, err = os.Stat(profile); !os.IsNotExist(err) {
				t.Fatal("catalog lookup created profile", err)
			}
		})
	}
}

func TestGrokModelsCLI(t *testing.T) {
	profile := t.TempDir()
	grant := fmt.Sprintf(`{"version":1,"access_token":"fixture-token","refresh_token":"fixture-refresh","account_id":"account","expires_at_ms":%d}`, time.Now().Add(time.Hour).UnixMilli())
	if err := gateway.WritePrivateFile(filepath.Join(profile, "grok-auth.json"), []byte(grant)); err != nil {
		t.Fatal(err)
	}
	for _, format := range []string{"text", "json"} {
		args := []string{"-test.run=^TestAskProcess$", "--", "models", "ls"}
		if format == "json" {
			args = append(args, "--json")
		}
		cmd := exec.Command(os.Args[0], args...)
		cmd.Env = append(os.Environ(), "GX_ASK_CHILD=1", "GX_MODELS_FIXTURE=1", "GX_PROVIDER=grok", "GX_MODEL=grok-fixture", "GX_HOME="+profile)
		raw, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatal(err, string(raw))
		}
		if format == "text" {
			if string(raw) != "[models] 1 available\n - grok-fixture · Grok subscription\n" {
				t.Fatal(string(raw))
			}
			continue
		}
		var result struct{ Models []map[string]any }
		if err := json.Unmarshal(raw, &result); err != nil || len(result.Models) != 1 || len(result.Models[0]) != 2 || result.Models[0]["id"] != "grok-fixture" || result.Models[0]["source"] != "Grok subscription" {
			t.Fatal(string(raw))
		}
	}
	for _, tc := range []struct{ response, code, message string }{
		{"empty", "", "[models] no models returned by Grok subscription\n"},
		{"unavailable", "GatewayUnavailable", "could not list models: Unavailable"},
		{"offline", "TransportFailure", "could not list models: couldn't connect to the model provider; check your network connection or firewall"},
	} {
		cmd := exec.Command(os.Args[0], "-test.run=^TestAskProcess$", "--", "models")
		cmd.Env = append(os.Environ(), "GX_ASK_CHILD=1", "GX_MODELS_FIXTURE=1", "GX_PROVIDER=grok", "GX_MODEL=grok-fixture", "GX_HOME="+profile, "GX_CATALOG_RESPONSE="+tc.response)
		if tc.code != "" {
			cmd.Args = append(cmd.Args, "--json")
		}
		raw, err := cmd.CombinedOutput()
		if tc.code == "" {
			if err != nil || string(raw) != tc.message {
				t.Fatalf("%s: %v %s", tc.response, err, raw)
			}
			continue
		}
		var result struct{ Code, Error string }
		if err == nil || cmd.ProcessState.ExitCode() != 1 || json.Unmarshal(raw, &result) != nil || result.Code != tc.code || result.Error != tc.message {
			t.Fatalf("%s: %v %s", tc.response, err, raw)
		}
	}

}

func TestCodexCatalogFailureCLI(t *testing.T) {
	for _, tc := range []struct{ response, code, detail string }{
		{"missing", "AuthenticationRejected", "AuthenticationRejected"},
		{"refused", "AuthenticationRejected", "AuthenticationRejected"},
		{"forbidden", "AuthenticationRejected", "AuthenticationRejected"},
		{"offline", "TransportFailure", "couldn't connect to the model provider; check your network connection or firewall"},
		{"rate-limited", "RateLimited", "Unavailable"},
		{"not-found", "Unavailable", "Unavailable"},
		{"unavailable", "GatewayUnavailable", "Unavailable"},
		{"malformed", "MalformedResponse", "MalformedResponse"},
	} {
		t.Run(tc.response, func(t *testing.T) {
			home := t.TempDir()
			cmd := exec.Command(os.Args[0], "-test.run=^TestAskProcess$", "--", "models", "--json")
			cmd.Env = append(os.Environ(), "HOME="+home, "GX_HOME="+filepath.Join(home, "profile"), "GX_PROVIDER=codex", "GX_MODEL=test-model", "GX_ASK_CHILD=1", "GX_MODELS_FIXTURE=1", "GX_CATALOG_RESPONSE="+tc.response, "GX_API_KEY=fixture", "GX_BASE_URL=http://model-list.invalid/v1")
			if tc.response == "missing" {
				cmd.Env = append(cmd.Env, "GX_API_KEY=", "GX_BASE_URL=")
			}
			raw, err := cmd.Output()
			var result struct{ Kind, Code, Error string }
			if err == nil || cmd.ProcessState.ExitCode() != 1 || json.Unmarshal(raw, &result) != nil || result.Kind != "models" || result.Code != tc.code || result.Error != "could not list models: "+tc.detail {
				t.Fatalf("exit %v, output %s", err, raw)
			}
		})
	}
}

func TestInteractiveModelSwitch(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestAskProcess$", "--")
	cmd.Dir = t.TempDir()
	cmd.Env = append(os.Environ(), "GX_ASK_CHILD=1", "GX_MODELS_FIXTURE=1", "GX_PROVIDER=chat", "GX_MODEL=initial", "GX_API_KEY=fixture", "GX_BASE_URL=http://fixture/v1", "GX_HOME="+t.TempDir())
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	cmd.Stderr = cmd.Stdout
	if err = cmd.Start(); err != nil {
		t.Fatal(err)
	}
	reader := bufio.NewReader(out)
	expect := func(fragment string) {
		t.Helper()
		var buf strings.Builder
		for !strings.HasSuffix(buf.String(), fragment) {
			b, err := reader.ReadByte()
			if err != nil {
				t.Fatalf("waiting for %q: %v, output %q", fragment, err, buf.String())
			}
			buf.WriteByte(b)
		}
	}
	send := func(s string) {
		t.Helper()
		if _, err := fmt.Fprintln(in, s); err != nil {
			t.Fatal(err)
		}
	}
	expect("gx> ")
	send("first prompt")
	expect("answered by initial")
	expect("gx> ")
	send("/model")
	expect("Model [1/1]> ")
	send("1")
	expect("Model: local-model")
	expect("gx> ")
	send("second prompt")
	expect("answered by local-model")
	expect("gx> ")
	send("/quit")
	if err = cmd.Wait(); err != nil {
		t.Fatal(err)
	}
	// Fresh one-shot sessions also inherit the choice on this connection.
	fresh := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestAskProcess$", "--", "ask", "--json", "--no-save", "first prompt")
	fresh.Dir = t.TempDir()
	fresh.Env = append(append([]string{}, cmd.Env...), "GX_MODEL=")
	data, err := fresh.CombinedOutput()
	var result askResult
	if err != nil || json.Unmarshal(data, &result) != nil || result.Final != "answered by local-model" {
		t.Fatalf("fresh: %v %s", err, data)
	}
	// A process override wins for this launch and leaves the saved choice intact.
	for _, tc := range []struct{ override, want string }{{"override", "override"}, {"", "local-model"}} {
		resumed := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestAskProcess$", "--", "ask", "--resume", "last", "--json", "continue the conversation")
		resumed.Dir = cmd.Dir
		resumed.Env = append(append([]string{}, cmd.Env...), "GX_MODEL="+tc.override)
		raw, err := resumed.CombinedOutput()
		var result askResult
		if err != nil || json.Unmarshal(raw, &result) != nil || result.Model != tc.want || result.Final != "answered by "+tc.want {
			t.Fatalf("resume with override %q: %v %s", tc.override, err, raw)
		}
	}

	resumed := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestAskProcess$", "--", "--continue", "interactive resume")
	resumed.Dir = cmd.Dir
	resumed.Env = append(append([]string{}, cmd.Env...), "GX_MODEL=")
	in, err = resumed.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	out, err = resumed.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	resumed.Stderr = resumed.Stdout
	if err = resumed.Start(); err != nil {
		t.Fatal(err)
	}
	reader = bufio.NewReader(out)
	// The printed transcript ends before the initial prompt is sent.
	expect("gx> ")
	expect("answered by local-model")
	expect("gx> ")
	send("/quit")
	if err = resumed.Wait(); err != nil {
		t.Fatal(err)
	}

}

func TestResumeRestoresBoundChatAfterProfileSwitch(t *testing.T) {
	repo, home := t.TempDir(), t.TempDir()
	for i, tc := range []struct {
		flags []string
		want  string
	}{
		{nil, "answered by original"},
		{nil, "answered by original"},
		{[]string{"--model", "override"}, "answered by override"},
		{nil, "answered by original"},
		{[]string{"--provider", "codex"}, "default"},
		{nil, "answered by original"},
	} {
		selected := "codex"
		args := []string{"-test.run=^TestAskProcess$", "--", "ask", "--json"}
		if i == 0 {
			selected = "chat"
		} else {
			args = append(args, "--resume", "last")
		}
		settings := fmt.Sprintf(`{"provider":%q,"models":{"codex":"test-model","chat":"original"}}`, selected)
		if err := os.WriteFile(filepath.Join(home, "settings.json"), []byte(settings), 0600); err != nil {
			t.Fatal(err)
		}
		args = append(args, tc.flags...)
		cmd := exec.Command(os.Args[0], append(args, "continue")...)
		cmd.Dir = repo
		cmd.Env = append(os.Environ(), "GX_ASK_CHILD=1", "GX_MODELS_FIXTURE=1", "GX_PROVIDER=", "GX_MODEL=", "GX_API_KEY=fixture", "GX_BASE_URL=http://fixture/v1", "GX_HOME="+home)
		raw, err := cmd.CombinedOutput()
		var result askResult
		if err != nil || json.Unmarshal(raw, &result) != nil || result.Final != tc.want {
			t.Fatalf("turn %d: %v %s", i, err, raw)
		}
	}
}

func TestResumedCodexEffortFollowsModel(t *testing.T) {
	repo, profile := t.TempDir(), t.TempDir()
	if err := os.WriteFile(filepath.Join(profile, "settings.json"), []byte(`{"effort":"medium"}`), 0600); err != nil {
		t.Fatal(err)
	}
	for i, tc := range []struct{ model, want string }{{"test-model", "high"}, {"gpt-5.6-luna", "default"}, {"medium-model", "medium"}, {"test-model", "low"}, {"test-model", "high"}, {"test-model", "low"}} {
		args := []string{"-test.run=^TestAskProcess$", "--", "ask", "--json", "--model", tc.model}
		if i > 0 {
			args = append(args, "--resume", "last")
		}
		if i == 0 || i == 4 {
			args = append(args, "--effort", "high")
		}
		cmd := exec.Command(os.Args[0], append(args, "continue")...)
		cmd.Dir = repo
		cmd.Env = append(os.Environ(), "GX_ASK_CHILD=1", "GX_MODELS_FIXTURE=1", "GX_PROVIDER=codex", "GX_API_KEY=fixture", "GX_BASE_URL=http://fixture/v1", "GX_HOME="+profile)
		raw, err := cmd.CombinedOutput()
		var result askResult
		if err != nil || json.Unmarshal(raw, &result) != nil || result.Final != tc.want {
			t.Fatalf("turn %d: %v %s", i, err, raw)
		}
	}
}

func TestFastLaunchOverrides(t *testing.T) {
	repo, profile := t.TempDir(), t.TempDir()
	for i, tc := range []struct {
		model, want string
		flags       []string
	}{
		{"test-model", "default priority", []string{"--no-fast", "--fast"}},
		{"test-model", "default", nil},
		{"test-model", "default", []string{"--fast", "--no-fast"}},
		{"medium-model", "default", []string{"--fast"}},
		{"test-model", "default", nil}, // An existing session keeps its original standard speed.
		{"test-model", "default priority", nil},
		{"test-model", "default", []string{"--no-fast"}},
		{"medium-model", "default", nil},
		{"test-model", "default priority", nil},
	} {
		if i == 4 || i == 7 {
			cmd := exec.Command(os.Args[0], "-test.run=^TestAskProcess$", "--", "config", "set", "fast_mode", fmt.Sprint(i == 4))
			cmd.Dir = repo
			cmd.Env = append(os.Environ(), "GX_ASK_CHILD=1", "GX_HOME="+profile)
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("config set: %v %s", err, out)
			}
		}
		args := []string{"-test.run=^TestAskProcess$", "--", "ask", "--json", "--model", tc.model}
		if i != 0 && i != 5 {
			args = append(args, "--resume", "last")
		}
		args = append(args, tc.flags...)
		cmd := exec.Command(os.Args[0], append(args, "continue")...)
		cmd.Dir = repo
		cmd.Env = append(os.Environ(), "GX_ASK_CHILD=1", "GX_MODELS_FIXTURE=1", "GX_PROVIDER=codex", "GX_API_KEY=fixture", "GX_BASE_URL=http://fixture/v1", "GX_HOME="+profile)
		raw, err := cmd.CombinedOutput()
		var result askResult
		if err != nil || json.Unmarshal(raw, &result) != nil || result.Final != tc.want {
			t.Fatalf("launch %d: %v %s", i, err, raw)
		}
	}
}

func TestConfiguredModelListing(t *testing.T) {
	for _, tc := range []struct {
		reply, reason string
		declare       bool
		want          []string
	}{
		{"mixed", "", true, []string{"declared", "server-b", "server-a"}},
		{"empty", "", true, []string{"declared"}},
		{"unavailable", "the server refused the request", true, []string{"declared"}},
		{"refused", "the server refused the request", false, []string{}},
		{"malformed", "the reply was not a model list", true, []string{"declared"}},
		{"timeout", "the server did not answer in time", true, []string{"declared"}},
		{"missing", "its key or a header is not set in the environment", false, []string{}},
	} {
		t.Run(tc.reply, func(t *testing.T) {
			home := t.TempDir()
			definition := map[string]any{"protocol": "openai-chat-completions", "base_url": "https://model-list.invalid/v1", "fetch_models": true, "auth": map[string]string{"type": "none"}}
			if tc.declare {
				definition["model_metadata"] = map[string]any{"declared": map[string]any{}}
			}
			if tc.reply == "missing" {
				definition["auth"] = map[string]string{"type": "bearer", "env": "GX_MISSING_LIST_KEY"}
			}
			if tc.reply == "timeout" {
				definition["timeouts"] = map[string]int{"first_response_ms": 150}
			}
			raw, err := json.Marshal(map[string]any{"providers": map[string]any{"local": definition}})
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(home, "settings.json"), raw, 0600); err != nil {
				t.Fatal(err)
			}
			cmd := exec.Command(os.Args[0], "-test.run=^TestAskProcess$", "--", "models", "ls", "--json")
			cmd.Env = append(os.Environ(), "GX_ASK_CHILD=1", "GX_HOME="+home, "GX_PROVIDER=local", "GX_MODEL=declared", "GX_MISSING_LIST_KEY=", "GX_MODELS_FIXTURE=1", "GX_CATALOG_RESPONSE="+tc.reply)
			var diagnostic bytes.Buffer
			cmd.Stderr = &diagnostic
			out, err := cmd.Output()
			var result struct {
				IDs    []string
				Count  int
				Hidden bool `json:"private_models_hidden"`
			}
			if err != nil || json.Unmarshal(out, &result) != nil || result.IDs == nil || !slices.Equal(result.IDs, tc.want) || result.Count != len(tc.want) || !result.Hidden {
				t.Fatalf("exit %v stdout=%s stderr=%s", err, out, &diagnostic)
			}
			want := ""
			if tc.reason != "" {
				want = "gx models: could not get the model list of local: " + tc.reason + "; showing the models in settings\n"
			}
			if diagnostic.String() != want {
				t.Fatalf("stderr %q, want %q", diagnostic.String(), want)
			}
		})
	}
}

func TestModelsListsInactiveConnections(t *testing.T) {
	home := t.TempDir()
	const declared = `{"protocol":"openai-chat-completions","base_url":"https://unused.invalid","auth":{"type":"none"},"model_metadata":{"first":{},"second":{}}}`
	const quiet = `{"protocol":"openai-chat-completions","base_url":"https://unused.invalid","auth":{"type":"none"},"fetch_models":true}`
	settings := `{"experimental":{"mods":true},"providers":{"local":` + declared + `,"remote":` + quiet + `}}`
	if err := os.WriteFile(filepath.Join(home, "settings.json"), []byte(settings), 0600); err != nil {
		t.Fatal(err)
	}
	folder := filepath.Join(home, "mods", ".store", "pack-0123456789abcdef")
	if err := os.MkdirAll(folder, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(folder, "mod.json"), []byte(`{"name":"pack","version":"1","providers":{"demo":`+declared+`}}`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(".store", filepath.Base(folder)), filepath.Join(home, "mods", "pack")); err != nil {
		t.Skip(err)
	}
	run := func(args ...string) string {
		cmd := exec.Command(os.Args[0], append([]string{"-test.run=^TestAskProcess$", "--", "models", "ls"}, args...)...)
		cmd.Env = append(os.Environ(), "GX_ASK_CHILD=1", "GX_HOME="+home, "GX_PROVIDER=local", "GX_MODEL=first", "GX_TEST_NO_HTTP=1")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("%v: %s", err, out)
		}
		return string(out)
	}
	text := run()
	if !strings.Contains(text, "[models] remote (settings): no models declared\n[models] demo (mod pack): 2 declared\n - first\n - second\n[models] use one with gx provider <name> or /provider\n") || strings.Contains(text, "[models] local (") {
		t.Fatal(text)
	}
	var result struct {
		Count       int
		Connections []json.RawMessage
	}
	raw := run("--json")
	if err := json.Unmarshal([]byte(raw), &result); err != nil || result.Count != 2 || len(result.Connections) != 2 {
		t.Fatal(raw, err)
	}
	if string(result.Connections[0]) != `{"name":"remote","source":"settings","mod":null,"ids":[]}` || string(result.Connections[1]) != `{"name":"demo","source":"mod","mod":"pack","ids":["first","second"]}` {
		t.Fatal(raw)
	}
}

func TestGatewayModelsCLI(t *testing.T) {
	for _, key := range []string{"accepted", "rejected", "", "unavailable", "malformed"} {
		t.Run("credential-"+key, func(t *testing.T) {
			cmd := exec.Command(os.Args[0], "-test.run=^TestAskProcess$", "--", "-provider", "gateway", "models", "--json")
			cmd.Env = append(os.Environ(), "GX_ASK_CHILD=1", "GX_MODELS_FIXTURE=1", "GX_HOME="+t.TempDir(), "GX_GATEWAY_BASE_URL=http://localhost:9876", "GX_API_KEY=unrelated", "VERCEL_OIDC_TOKEN=", "AI_GATEWAY_API_KEY="+key)
			raw, err := cmd.CombinedOutput()
			var result struct {
				IDs    []string
				Models []struct {
					ID, Name        string
					Efforts         []string
					Fast, Ultrafast bool
				}
				Hidden bool `json:"private_models_hidden"`
				Code   string
			}
			if decodeErr := json.Unmarshal(raw, &result); decodeErr != nil {
				t.Fatal(string(raw), decodeErr)
			}
			switch key {
			case "unavailable", "malformed":
				want := map[string]string{"unavailable": "GatewayUnavailable", "malformed": "MalformedResponse"}[key]
				if err == nil || result.Code != want {
					t.Fatal(string(raw), err)
				}
			default:
				if err != nil || result.Hidden != (key != "accepted") || !slices.Equal(result.IDs, []string{"google/gemini-4-neon", "google/gemini-4-hydrogen", "openai/astra"}) || len(result.Models) != 3 {
					t.Fatal(string(raw), err)
				}
				astra := result.Models[2]
				if astra.Name != "Astra" || !astra.Fast || !astra.Ultrafast || !slices.Equal(astra.Efforts, []string{"low", "high"}) {
					t.Fatal(string(raw))
				}
			}
		})
	}
}

func TestAskWorkspaceModelOnLaunchAndResume(t *testing.T) {
	repo, home := t.TempDir(), t.TempDir()
	save := func(id string) {
		t.Helper()
		raw := fmt.Sprintf(`{"provider":"codex","models":{"chat":"global"},"workspaces":{%q:{"provider":"chat","models":{"chat":%q}}}}`, repo, id)
		if err := os.WriteFile(filepath.Join(home, "settings.json"), []byte(raw), 0600); err != nil {
			t.Fatal(err)
		}
	}
	ask := func(want string, args ...string) {
		t.Helper()
		argv := append([]string{"-test.run=^TestAskProcess$", "--", "ask", "--json"}, args...)
		cmd := exec.Command(os.Args[0], append(argv, "hello")...)
		cmd.Dir = repo
		cmd.Env = append(os.Environ(), "GX_ASK_CHILD=1", "GX_MODELS_FIXTURE=1", "GX_PROVIDER=", "GX_MODEL=", "GX_API_KEY=fixture", "GX_BASE_URL=http://fixture/v1", "GX_HOME="+home)
		raw, err := cmd.CombinedOutput()
		var r askResult
		if err != nil || json.Unmarshal(raw, &r) != nil || r.Final != "answered by "+want {
			t.Fatalf("ask %v: %v %s", args, err, raw)
		}
	}
	save("workspace")
	ask("first-override", "--model", "first-override")
	ask("workspace", "--resume", "last")
	save("changed")
	ask("workspace", "--resume", "last")
	ask("override", "--model", "override", "--resume", "last")
	ask("workspace", "--resume", "last")
	cmd := exec.Command(os.Args[0], "-test.run=^TestAskProcess$", "--", "--resume", "last")
	cmd.Dir = repo
	cmd.Env = append(os.Environ(), "GX_ASK_CHILD=1", "GX_PROVIDER=chat", "GX_MODEL=", "GX_HOME="+home, "GX_MODELS_FIXTURE=1", "GX_API_KEY=fixture", "GX_BASE_URL=http://fixture/v1")
	cmd.Stdin = strings.NewReader("/status\n/quit\n")
	if raw, err := cmd.CombinedOutput(); err != nil || !strings.Contains(string(raw), "Model  changed") {
		t.Fatalf("interactive provider override: %v %s", err, raw)
	}
	ask("changed", "--resume", "last", "--provider", "chat")
	ask("workspace", "--resume", "last")
	ask("changed", "--no-save")
}

func TestMissingModelBeforeProviderRequest(t *testing.T) {
	for _, tc := range []struct{ name, code string }{{"codex", "CodexModelNotSelected"}, {"grok", "GrokModelNotSelected"}, {"local", "ConfiguredModelNotSelected"}} {
		t.Run(tc.name, func(t *testing.T) {
			home, repo := t.TempDir(), t.TempDir()
			config := `{"providers":{"local":{"protocol":"openai-chat-completions","base_url":"https://unused.invalid","auth":{"type":"none"},"model_metadata":{"declared":{}}}}}`
			if err := os.WriteFile(filepath.Join(home, "settings.json"), []byte(config), 0600); err != nil {
				t.Fatal(err)
			}
			run := func(args ...string) (string, error) {
				t.Helper()
				cmd := exec.Command(os.Args[0], append([]string{"-test.run=^TestAskProcess$", "--"}, args...)...)
				cmd.Dir = repo
				cmd.Env = append(os.Environ(), "GX_ASK_CHILD=1", "GX_TEST_NO_HTTP=1", "GX_HOME="+home, "GX_PROVIDER="+tc.name, "GX_MODEL=")
				raw, err := cmd.CombinedOutput()
				return string(raw), err
			}
			for _, args := range [][]string{{"status", "--json"}, {"models", "--json"}, {"models", "ls", "--json"}, {"ask", "hello"}} {
				got, err := run(args...)
				if err == nil || !strings.Contains(got, "--model or GX_MODEL") {
					t.Fatalf("%v: %v %s", args, err, got)
				}
			}
			for _, args := range [][]string{{"ask", "--json", "hello"}, {"ask", "--resume", "last", "--json", "hello"}, {"ask", "--resume", "missing", "--json", "hello"}} {
				raw, err := run(args...)
				var result askResult
				if err == nil || json.Unmarshal([]byte(raw), &result) != nil || result.Error != tc.code || result.Session != "" || result.Steps != 0 {
					t.Fatalf("%v: %v %s", args, err, raw)
				}
			}
		})
	}
}

func TestGoogleProviderSelectionAndCatalog(t *testing.T) {
	home, repo := t.TempDir(), t.TempDir()
	run := func(status int, envProvider string, args ...string) string {
		t.Helper()
		cmd := exec.Command(os.Args[0], append([]string{"-test.run=^TestAskProcess$", "--"}, args...)...)
		cmd.Dir = repo
		cmd.Env = append(os.Environ(), "GX_ASK_CHILD=1", "GX_TEST_NO_HTTP=1", "GX_HOME="+home, "GX_PROVIDER="+envProvider, "GX_DISABLE_KEYCHAIN=1", "GX_MODEL=gemini-4-neon", "GEMINI_API_KEY=")
		raw, _ := cmd.CombinedOutput()
		if cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != status {
			t.Fatalf("%v: expected exit %d, got %s", args, status, raw)
		}
		return string(raw)
	}
	for _, verb := range []string{"models", "status"} {
		if got := run(1, "google", verb, "--json"); got != "gx: unknown configured provider\n" {
			t.Fatalf("%s: %s", verb, got)
		}
	}
	for _, explicit := range []bool{false, true} {
		args, status := []string{"ask", "--json", "hello"}, 1
		if explicit {
			args = append(args, "--provider", "google")
			status = 2
		}
		var result askResult
		raw := run(status, "google", args...)
		if json.Unmarshal([]byte(raw), &result) != nil || result.Error != "UnknownConfiguredProvider" || result.Session != "" || result.Steps != 0 || result.Exit != status {
			t.Fatal(raw)
		}
	}
	if err := os.WriteFile(filepath.Join(home, "settings.json"), []byte(`{"experimental":{"google":true},"provider":"google"}`), 0600); err != nil {
		t.Fatal(err)
	}
	var catalog struct {
		Hidden bool `json:"private_models_hidden"`
		Models []map[string]any
	}
	raw := run(0, "", "models", "--json")
	if err := json.Unmarshal([]byte(raw), &catalog); err != nil || !catalog.Hidden || len(catalog.Models) != 4 || len(catalog.Models[0]) != 6 || catalog.Models[0]["name"] != "Gemini 4 Neon" || catalog.Models[0]["source"] != "Google" {
		t.Fatal(raw)
	}
}
