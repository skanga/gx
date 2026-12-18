package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"gx/internal/model"
	"gx/internal/profile"
	"gx/internal/session"
)

type askFixture struct {
	requests  int
	timedBody string
}

func (f *askFixture) RoundTrip(r *http.Request) (*http.Response, error) {
	if os.Getenv("GX_TEST_STREAM_FD") == "3" {
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": []string{"text/event-stream"}}, Body: os.NewFile(3, "scripted response")}, nil
	}
	if os.Getenv("GX_TEST_NO_HTTP") == "1" {
		panic("unexpected HTTP request in offline CLI test")
	}
	if r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/models") {
		return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`{"data":[]}`))}, nil
	}
	if marker := os.Getenv("GX_TEST_HELD_REQUEST"); marker != "" {
		if err := os.WriteFile(marker, nil, 0600); err != nil {
			return nil, err
		}
		<-r.Context().Done()
		return nil, r.Context().Err()
	}
	if os.Getenv("GX_TEST_SLOW_HEADERS") != "" && f.requests == 1 {
		b, err := io.ReadAll(r.Body)
		if err != nil {
			return nil, err
		}
		if f.timedBody == "" {
			f.timedBody = string(b)
			<-r.Context().Done()
			return nil, r.Context().Err()
		}
		if string(b) != f.timedBody {
			return nil, fmt.Errorf("resend changed the tool result request")
		}
		r.Body = io.NopCloser(bytes.NewReader(b))
	}
	var in struct {
		Messages []struct{ Role, Content string }
		Tools    []struct {
			Function struct {
				Name       string
				Parameters struct{ Properties map[string]json.RawMessage }
			}
		}
	}
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		return nil, err
	}
	if want := os.Getenv("GX_TEST_SHELL_RUNNER"); want != "" {
		found := false
		for _, tool := range in.Tools {
			if tool.Function.Name == "shell" {
				found = true
				if (tool.Function.Parameters.Properties["runner"] != nil) != (want == "on") {
					return nil, fmt.Errorf("unexpected runner field in shell schema, want %s", want)
				}
			}
		}
		if !found {
			return nil, fmt.Errorf("missing shell tool")
		}
	}
	if placement := os.Getenv("GX_TEST_READ_PLACEMENT"); placement != "" {
		direct := false
		for _, tool := range in.Tools {
			if tool.Function.Name == "read_file" {
				direct = true
			}
		}
		if direct != (placement == "direct") {
			return nil, fmt.Errorf("unexpected read_file placement, want %s", placement)
		}
	}
	if expected := os.Getenv("GX_TEST_PRIOR_ASSISTANT"); expected != "" {
		found := false
		for _, m := range in.Messages {
			if m.Role == "assistant" && m.Content == expected {
				found = true
				break
			}
		}
		if !found {
			return nil, fmt.Errorf("missing prior assistant message %q", expected)
		}
	}
	if expected, ok := os.LookupEnv("GX_TEST_EXPECT_PROMPT"); ok && f.requests == 0 {
		if len(in.Messages) == 0 || in.Messages[len(in.Messages)-1].Content != expected {
			return nil, fmt.Errorf("provider received unexpected prompt")
		}
	}
	if path := os.Getenv("GX_TEST_CAPTURE_PROMPT"); path != "" && f.requests == 0 {
		if err := os.WriteFile(path, []byte(in.Messages[len(in.Messages)-1].Content), 0600); err != nil {
			return nil, err
		}
	}
	draftTool := os.Getenv("GX_TEST_DRAFT_TOOL") == "1"
	f.requests++
	var delta any
	reason := "stop"
	switch f.requests {
	case 1:
		if reply := os.Getenv("GX_TEST_FINAL_REPLY"); reply != "" && !draftTool {
			delta = map[string]string{"content": reply}
			break
		}
		if want := os.Getenv("GX_TEST_CONTEXT"); want != "" {
			found := false
			for _, m := range in.Messages {
				if m.Role == "system" && strings.Contains(m.Content, "PROJECT_CONTEXT_FIXTURE") {
					found = true
				}
			}
			if found != (want == "on") {
				return nil, fmt.Errorf("unexpected project instructions: present=%t", found)
			}
		}
		if want := os.Getenv("GX_TEST_SKILL_TAIL"); want != "" {
			last := in.Messages[len(in.Messages)-1]
			if last.Role != "user" || !strings.HasPrefix(last.Content, "$ask-fixture test\n\nExplicitly invoked skill content") || !strings.Contains(last.Content, want) {
				return nil, fmt.Errorf("missing explicit skill")
			}
			delta = map[string]string{"content": "Loaded."}
			break
		}
		if in.Messages[len(in.Messages)-1].Content != "inspect file" && !draftTool {
			return nil, fmt.Errorf("unexpected prompt")
		}
		reason = "tool_calls"
		function := map[string]string{"name": "read_file", "arguments": `{"path":"sample.txt"}`}
		if args := os.Getenv("GX_TEST_SHELL_ARGUMENTS"); args != "" {
			function = map[string]string{"name": "shell", "arguments": args}
		}
		delta = map[string]any{"content": "Checking.\n", "tool_calls": []any{map[string]any{"id": "c1", "index": 0, "type": "function", "function": function}}}
	case 2:
		last := in.Messages[len(in.Messages)-1]
		if last.Role != "tool" || os.Getenv("GX_TEST_SHELL_ARGUMENTS") == "" && last.Content != "<path>sample.txt</path>\n<content>\n1\tfrom fixture\n</content>" {
			return nil, fmt.Errorf("missing read result")
		}
		reply := "Verified."
		if draftTool {
			reply = os.Getenv("GX_TEST_FINAL_REPLY")
		}
		delta = map[string]string{"content": reply}
	default:
		return nil, fmt.Errorf("extra call")
	}
	data, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"delta": delta, "finish_reason": reason}}, "usage": map[string]any{"prompt_tokens": 4, "completion_tokens": 2, "prompt_tokens_details": map[string]int{"cached_tokens": f.requests}}})
	return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("data: " + string(data) + "\n\ndata: [DONE]\n\n"))}, nil
}

// Re-execute the normal entry point with an offline HTTP transport so stdin,
// stdout, stderr and process exit codes are exercised on every platform.
func TestAskProcess(t *testing.T) {
	if os.Getenv("GX_ASK_CHILD") != "1" {
		return
	}
	for i, arg := range os.Args {
		if arg == "--" {
			os.Args = append([]string{"gx"}, os.Args[i+1:]...)
			break
		}
	}
	// The subprocess fixture drives interactive conversations through pipes.
	t.Setenv("GX_LINE_MODE", "1")
	http.DefaultTransport = &askFixture{}
	if os.Getenv("GX_TEST_CUSTOM_REPLAY") != "" {
		http.DefaultTransport = customReplayFixture{}
	}
	if os.Getenv("GX_TEST_GEMINI_REPLAY") != "" {
		http.DefaultTransport = geminiResumeFixture{}
	}
	if os.Getenv("GX_TEST_CODEX_REPLAY") != "" {
		http.DefaultTransport = codexResumeFixture{}
	}
	if os.Getenv("GX_FX_REPAIR") == "1" {
		http.DefaultTransport = &resumeRepairFixture{}
	}
	if os.Getenv("GX_GROK_TURN_FIXTURE") == "1" {
		http.DefaultTransport = &grokTurnFixture{}
	}
	if os.Getenv("GX_TEST_DELEGATE") == "1" {
		http.DefaultTransport = delegateFixture{workingStatusRead: make(chan struct{}), writerStarted: make(chan struct{})}
	}
	if os.Getenv("GX_GATEWAY_TURN_FIXTURE") == "1" {
		http.DefaultTransport = &gatewayTurnFixture{}
	}
	if os.Getenv("GX_CODEX_USAGE_FIXTURE") != "" {
		http.DefaultTransport = codexUsageFixture{}
	}
	if os.Getenv("GX_CREDITS_FIXTURE") != "" {
		http.DefaultTransport = creditsFixture{}
	}
	if os.Getenv("GX_MODELS_FIXTURE") == "1" {
		http.DefaultTransport = catalogFixture{}
	}
	if os.Getenv("GX_IMAGE_SWITCH") != "" {
		http.DefaultTransport = &imageSwitchGateway{}
	}
	if os.Getenv("GX_DAMAGED_IMAGE_GATEWAY") != "" {
		http.DefaultTransport = &damagedImageGateway{}
	}
	if os.Getenv("GX_IMAGE_FIXTURE") == "1" {
		http.DefaultTransport = imageFixture{}
	}
	main()
	os.Exit(0)
}
func TestAskMissingCredentialsBeforeSession(t *testing.T) {
	for _, tc := range []struct{ provider, format, help string }{
		{"gateway", "--json", "AI_GATEWAY_API_KEY"},
		{"codex", "--stream-events", "gx login codex"},
		{"grok", "--quiet", "gx login grok"},
		{"google", "--json", "GEMINI_API_KEY"},
		{"local", "--json", "configured provider credential"},
	} {
		t.Run(tc.provider, func(t *testing.T) {
			repo, home := t.TempDir(), t.TempDir()
			settings := `{"experimental":{"google":true},"providers":{"local":{"protocol":"openai-chat-completions","base_url":"https://example.invalid/v1","auth":{"type":"bearer","env":"GX_ABSENT_FIXTURE_KEY"}}}}`
			if err := os.WriteFile(filepath.Join(home, profile.SettingsFile), []byte(settings), 0600); err != nil {
				t.Fatal(err)
			}
			cmd := exec.Command(os.Args[0], "-test.run=^TestAskProcess$", "--", "ask", "--provider", tc.provider, "--model", "fixture", tc.format, "hello")
			cmd.Dir = repo
			cmd.Env = append(os.Environ(), "GX_ASK_CHILD=1", "GX_TEST_NO_HTTP=1", "GX_HOME="+home, "HOME="+filepath.Dir(home),
				"GX_DISABLE_KEYCHAIN=1", "GX_MODE=auto", "GX_API_KEY=", "GX_BASE_URL=", "AI_GATEWAY_API_KEY=", "VERCEL_OIDC_TOKEN=", "GEMINI_API_KEY=", "GX_ABSENT_FIXTURE_KEY=")
			var diag bytes.Buffer
			cmd.Stderr = &diag
			raw, err := cmd.Output()
			if err == nil || cmd.ProcessState.ExitCode() != 1 || !strings.Contains(diag.String(), tc.help) {
				t.Fatalf("exit %v, stderr %q, stdout %s", err, diag.String(), raw)
			}
			if tc.format == "--quiet" {
				if len(raw) != 0 {
					t.Fatalf("unexpected stdout %s", raw)
				}
			} else {
				var result struct {
					askResult
					Type string
				}
				if err := json.Unmarshal(raw, &result); err != nil || result.Error != "MissingCredentials" || result.Exit != 1 || result.Session != "" || result.Model != "" || result.Steps != 0 || (tc.format == "--stream-events" && result.Type != "result") {
					t.Fatalf("unexpected result %s (%v)", raw, err)
				}
			}
			if _, err := os.Stat(filepath.Join(home, "sessions")); !os.IsNotExist(err) {
				t.Fatalf("session storage touched: %v", err)
			}
		})
	}
}

func TestAskResumeLookupFailures(t *testing.T) {
	for _, tc := range []struct{ id, label, message string }{
		{"last", "NoSavedSessions", "no saved sessions"},
		{"absent-session", "SessionNotFound", "session not found"},
		{"../invalid", "InvalidArgument", "invalid argument"},
	} {
		for _, format := range []string{"", "--json", "--stream-events"} {
			args := []string{"-test.run=^TestAskProcess$", "--", "ask", "--resume", tc.id}
			if format != "" {
				args = append(args, format)
			}
			cmd := exec.Command(os.Args[0], append(args, "continue")...)
			cmd.Dir = t.TempDir()
			cmd.Env = append(os.Environ(), "GX_ASK_CHILD=1", "GX_HOME="+t.TempDir(), "GX_PROVIDER=codex", "GX_MODEL=test")
			var stderr bytes.Buffer
			cmd.Stderr = &stderr
			raw, err := cmd.Output()
			if err == nil || cmd.ProcessState.ExitCode() != 1 {
				t.Fatalf("%s %s: %v %s", tc.id, format, err, raw)
			}
			want := "gx: " + tc.message + "\n"
			switch format {
			case "--json":
				want = ""
			case "--stream-events":
				want = "gx ask: " + tc.message + "\n"
			}
			if stderr.String() != want {
				t.Fatalf("%s %s: stderr %q, want %q", tc.id, format, stderr.String(), want)
			}
			if format == "" {
				if len(raw) != 0 {
					t.Fatal(string(raw))
				}
				continue
			}
			var result struct{ Type, Error string }
			if json.Unmarshal(raw, &result) != nil || result.Error != tc.label || format == "--stream-events" && result.Type != "result" {
				t.Fatal(string(raw))
			}
		}
	}
}

func TestAskResumeMissingCredentialsPreservesSession(t *testing.T) {
	repo, home := t.TempDir(), t.TempDir()
	if err := os.Mkdir(filepath.Join(repo, ".git"), 0700); err != nil {
		t.Fatal(err)
	}
	s, err := session.Open(home, repo, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SetModelOptions("gateway", "fixture", "low", nil, ""); err != nil {
		t.Fatal(err)
	}
	for _, m := range []model.Message{{Role: "user", Content: "first"}, {Role: "assistant", Content: "answer"}} {
		if err := s.Append(m); err != nil {
			t.Fatal(err)
		}
	}
	id := s.ID()
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestAskProcess$", "--", "ask", "--resume", id, "--effort", "high", "--json", "hello")
	cmd.Dir = repo
	cmd.Env = append(os.Environ(), "GX_ASK_CHILD=1", "GX_HOME="+home, "GX_MODE=auto", "GX_PROVIDER=", "GX_MODEL=", "GX_DISABLE_KEYCHAIN=1", "GX_TEST_NO_HTTP=1", "AI_GATEWAY_API_KEY=", "VERCEL_OIDC_TOKEN=")
	raw, err := cmd.Output()
	var reply askResult
	if err == nil || cmd.ProcessState.ExitCode() != 1 || json.Unmarshal(raw, &reply) != nil || reply.Error != "MissingCredentials" || reply.Session != "" {
		t.Fatalf("resume: %s (%v)", raw, err)
	}
	s, err = session.OpenID(home, repo, id)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if got := s.SavedEffort(); got != "low" || len(s.Messages()) != 2 {
		t.Fatalf("effort %q, messages %d", got, len(s.Messages()))
	}
}

func TestAskCLI(t *testing.T) {
	repo, home := t.TempDir(), filepath.Join(t.TempDir(), "gx")
	if err := os.Mkdir(filepath.Join(repo, ".git"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "sample.txt"), []byte("from fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	invokeCLI := func(input string, code int, args ...string) string {
		t.Helper()
		cmd := exec.Command(os.Args[0], append([]string{"-test.run=^TestAskProcess$", "--"}, args...)...)
		cmd.Dir = repo
		cmd.Env = append(os.Environ(), "GX_ASK_CHILD=1", "GX_HOME="+home, "GX_MODEL=fixture", "GX_PROVIDER=chat", "GX_BASE_URL=http://fixture", "GX_MODE=auto")
		cmd.Stdin = strings.NewReader(input)
		var out, diag bytes.Buffer
		cmd.Stdout = &out
		cmd.Stderr = &diag
		_ = cmd.Run()
		if cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != code {
			t.Fatalf("expected exit %d, stdout %s stderr %s", code, &out, &diag)
		}
		return out.String()
	}
	invoke := func(input string, code int, args ...string) string {
		t.Helper()
		return invokeCLI(input, code, append([]string{"ask"}, args...)...)
	}
	var result askResult
	check := func(raw string) {
		t.Helper()
		if err := json.Unmarshal([]byte(raw), &result); err != nil {
			t.Fatal(err, raw)
		}
	}
	const markdown = "# Heading\nA **bold** word, `code`, and [docs](https://example.com).\n"
	t.Setenv("GX_TEST_FINAL_REPLY", markdown)
	t.Setenv("GX_TEST_SHELL_RUNNER", "on")
	invoke("", 0, "--no-save", "--config", "experimental.sandbox_execution=on", "--config", "status_line.context=false", "render")
	t.Setenv("GX_TEST_SHELL_RUNNER", "off")
	invoke("", 0, "--no-save", "--config", "experimental.sandbox_execution=on", "--config", "experimental.sandbox_execution=off", "render")
	invoke("", 0, "--no-save", "render")
	t.Setenv("GX_TEST_SHELL_RUNNER", "")
	t.Setenv("GX_TEST_READ_PLACEMENT", "toolbox")
	invoke("", 0, "--no-save", "--config", "tool_placement.read_file=TOOLBOX", "render")
	t.Setenv("GX_TEST_READ_PLACEMENT", "direct")
	invoke("", 0, "--no-save", "--config", "tool_placement.read_file=toolbox", "--config", "tool_placement.read_file=direct", "render")
	invoke("", 0, "--no-save", "render")
	t.Setenv("GX_TEST_READ_PLACEMENT", "")
	if raw := invoke("", 0, "--no-save", "render"); raw != markdown {
		t.Fatal(raw)
	}
	check(invoke("", 0, "--no-save", "--json", "render"))
	if result.Output != markdown || result.Final != markdown {
		t.Fatal(result)
	}
	t.Setenv("GX_TEST_FINAL_REPLY", "")
	check(invoke("inspect file", 0, "--no-save", "--json"))
	if result.Final != "Verified." || result.Output != "Checking.\nVerified." || result.Session != "" || result.Steps != 1 || len(result.Calls) != 1 || result.Calls[0].Status != "success" || result.Usage.Input == nil || *result.Usage.Input != 8 || result.Usage.CacheRead == nil || *result.Usage.CacheRead != 3 || result.Usage.CacheWrite != nil {
		t.Fatal(result)
	}
	if _, err := os.Stat(home); !os.IsNotExist(err) {
		t.Fatal("no-save created profile", err)
	}
	dir := filepath.Join(repo, ".agents", "skills", "ask-fixture")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	const tail = "ASK_SKILL_TAIL"
	if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte("---\nname: ask-fixture\n---\n"+strings.Repeat("instruction line\n", 5000)+tail), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GX_TEST_SKILL_TAIL", tail)
	check(invoke("", 0, "--no-save", "--json", "$ask-fixture test"))
	if result.Final != "Loaded." || len(result.Calls) != 0 {
		t.Fatal(result)
	}
	t.Setenv("GX_TEST_SKILL_TAIL", "")
	if err := os.WriteFile(filepath.Join(repo, ".gx.json"), []byte(`{"max_agent_steps":1}`), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GX_MAX_AGENT_STEPS", "invalid")
	check(invoke("inspect file", 1, "--no-save", "--json"))
	if result.Error != "StepLimit" || len(result.Calls) != 1 || result.Calls[0].Status != "success" || len(result.Notices) != 1 || !strings.Contains(result.Final, "step limit reached") {
		t.Fatal(result)
	}
	t.Setenv("GX_MAX_AGENT_STEPS", "0")
	check(invoke("inspect file", 0, "--no-save", "--json"))
	if result.Final != "Verified." {
		t.Fatal(result)
	}
	t.Setenv("GX_MAX_AGENT_STEPS", "")
	if err := os.WriteFile(filepath.Join(repo, "AGENTS.md"), []byte("PROJECT_CONTEXT_FIXTURE"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, cfg := range []struct{ value, want string }{{"false", "off"}, {"true", "on"}} {
		if err := os.WriteFile(filepath.Join(repo, ".gx.json"), []byte(`{"context":`+cfg.value+`}`), 0600); err != nil {
			t.Fatal(err)
		}
		t.Setenv("GX_TEST_CONTEXT", cfg.want)
		check(invoke("inspect file", 0, "--no-save", "--json"))
	}
	// The saved workspace override controls the actual system message. The
	// following request may override it without changing the settings file.
	if err := os.MkdirAll(home, 0700); err != nil {
		t.Fatal(err)
	}
	workspace, err := filepath.EvalSymlinks(repo)
	if err != nil {
		t.Fatal(err)
	}
	doc, err := json.Marshal(map[string]any{"context": true, "workspaces": map[string]any{workspace: map[string]bool{"context": false}}})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(home, "settings.json")
	if err := os.WriteFile(path, doc, 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GX_TEST_CONTEXT", "off")
	check(invoke("inspect file", 0, "--no-save", "--json"))
	t.Setenv("GX_TEST_CONTEXT", "on")
	check(invoke("inspect file", 0, "--no-save", "--config", "context=on", "--json"))
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GX_TEST_CONTEXT", "off")
	check(invoke("inspect file", 0, "--no-save", "--config", "context=true", "--config", "context=off", "--json"))
	t.Setenv("GX_TEST_CONTEXT", "on")
	check(invoke("inspect file", 0, "--no-save", "--json"))
	check(invoke("inspect file", 1, "--no-save", "--config", "max_agent_steps=1", "--json"))
	if result.Error != "StepLimit" {
		t.Fatal(result)
	}
	t.Setenv("GX_MAX_AGENT_STEPS", "0")
	check(invoke("inspect file", 0, "--no-save", "--config", "max_agent_steps=1", "--json"))
	t.Setenv("GX_MAX_AGENT_STEPS", "")
	check(invoke("inspect file", 2, "--config", "fast_mode=bogus", "--config", "fast_mode=on", "--json"))
	if result.Error != "InvalidAskArgs" {
		t.Fatal(result)
	}
	t.Setenv("GX_TEST_CONTEXT", "off")
	check(invokeCLI("inspect file", 0, "--context-limit", "project_instruction_file_bytes=0", "ask", "--no-save", "--json"))
	if len(result.Notices) != 1 || result.Notices[0].Topic != "system" || result.Notices[0].Tone != "neutral" || !strings.Contains(result.Notices[0].Text, "AGENTS.md") || !strings.Contains(result.Notices[0].Text, "effective=0 bytes") {
		t.Fatal(result.Notices)
	}

	t.Setenv("GX_TEST_CONTEXT", "")
	lines := strings.Split(strings.TrimSpace(invoke("", 0, "--stream-events", "--full-access", "inspect", "file")), "\n")
	want := []string{"turn_start", "tool_start", "tool_end", "result"}
	if len(lines) != len(want) {
		t.Fatal(lines)
	}
	for i, line := range lines {
		var e struct{ Type string }
		if json.Unmarshal([]byte(line), &e) != nil || e.Type != want[i] {
			t.Fatal(line)
		}
	}
	result = askResult{}
	check(invoke("", 1, "--json", "--no-save", "--ask", "inspect file"))
	if result.Error != "NonInteractivePermissionRequired" || !result.Partial {
		t.Fatal(result)
	}
	check(invoke("", 2, "--json", "--no-save"))
	if result.Error != "MissingPrompt" {
		t.Fatal(result)
	}
	if got := invoke("", 0, "--no-save", "inspect file"); got != "Checking.\nVerified." {
		t.Fatal(got)
	}
	t.Setenv("GX_TEST_FINAL_REPLY", "Done.")
	check(invoke("", 0, "--json", "こんにちは。日本語で返答してください。"))
	id := result.Session
	for i, prompt := range []string{"👍", "aя"} {
		target := id
		if i == 1 {
			target = filepath.Join(home, "session-files", id)
		}
		check(invoke("", 0, "--json", "--resume", target, prompt))
		if result.Session != id {
			t.Fatal("resumed another session", result)
		}
		page, err := session.LatestSummary(home, repo)
		if err != nil || page.Language != "ja" || page.ID != id {
			t.Fatal(page, err)
		}
		detail, err := session.Inspect(home, repo, id, 0)
		if err != nil || detail.Language != "ja" {
			t.Fatal(detail, err)
		}
	}

}

func TestOneRunConfigDiagnostics(t *testing.T) {
	for _, tc := range []struct{ option, diagnostic string }{
		{"fast_mdoe=true", "unknown setting fast_mdoe (did you mean fast_mode?)"},
		{"sound.tur_end=on", "unknown setting sound.tur_end (did you mean sound.turn_end?)"},
		{"permission_mode=ask", "can't change permission_mode with --config; use /permissions in a session, or --permission-mode for one run"},
		{"status_line.context=x\ny", `invalid value for status_line.context: x\x0ay (use true or false)`},
	} {
		cmd := exec.Command(os.Args[0], "-test.run=^TestAskProcess$", "--", "ask", "--config", tc.option, "--no-save", "hello")
		cmd.Env = append(os.Environ(), "GX_HOME="+t.TempDir(), "GX_ASK_CHILD=1", "GX_TEST_NO_HTTP=1")
		output, err := cmd.CombinedOutput()
		if err == nil || cmd.ProcessState.ExitCode() != 2 || !strings.Contains(string(output), tc.diagnostic) {
			t.Fatalf("%q: %v %s", tc.option, err, output)
		}
	}
}

func TestAskPromptInput(t *testing.T) {
	repo := t.TempDir()
	storage := filepath.Join(t.TempDir(), "state")
	for _, tc := range []struct {
		name               string
		args               []string
		stdin, want, label string
		code               int
		diagnostic         bool
	}{
		{"trim", []string{"--json"}, " \t\r\nA\nB\t ", "A\nB", "", 0, false},
		{"unicode space", []string{"--json"}, "\u00a0", "\u00a0", "", 0, false},
		{"options among words", []string{"a", "--json", "b", "--", "--model", " c "}, "\xff", "a b --model  c ", "", 0, false},
		{"blank operand", []string{"--json", "  "}, "piped", "  ", "", 0, false},
		{"output option as value", []string{"--system", "--stream-events", "x", "--json"}, "", "x", "", 0, false},
		{"exact limit", []string{"--json"}, strings.Repeat(" ", (8<<20)-1) + "z", "z", "", 0, false},
		{"over limit", []string{"--json"}, strings.Repeat(" ", (8<<20)+1), "", "PromptResourceLimitExceeded", 1, false},
		{"invalid UTF-8", []string{"--json"}, "\xff", "", "InvalidPromptText", 1, false},
		{"NUL", []string{"--stream-events"}, "a\x00b", "", "InvalidPromptText", 1, true},
		{"missing", []string{"--json"}, "\r\n", "", "MissingPrompt", 2, false},
		{"foreign resume folder without prompt", []string{"--resume", repo, "--json"}, "", "", "InvalidAskArgs", 2, false},
		{"unknown option", []string{"prompt", "--bogus", "--json"}, "", "", "InvalidAskArgs", 2, false},
		{"invalid output switch after JSON", []string{"--json", "--stream-events=false"}, "", "", "InvalidAskArgs", 2, false},
		{"invalid JSON switch before events", []string{"--json=true", "--stream-events"}, "", "", "InvalidAskArgs", 2, true},
		{"interactive flag before JSON", []string{"--profile", "--json"}, "", "", "InvalidAskArgs", 2, false},
		{"bad permission mode before override", []string{"--mode", "bogus", "--ask", "--json"}, "", "", "InvalidAskArgs", 2, false},
		{"mode alias", []string{"--permission-mode", "ASK", "--json", "hello"}, "", "hello", "", 0, false},
		{"invalid provider name", []string{"--provider", "--json", "--stream-events"}, "", "", "InvalidAskArgs", 2, true},
		{"undefined provider", []string{"--provider", "absent", "prompt", "--json"}, "", "", "UnknownConfiguredProvider", 2, false},
		{"undefined provider without prompt", []string{"--provider", "absent", "--json"}, "", "", "MissingPrompt", 2, false},
		{"blank model before valid model", []string{"--model", "  ", "--model", "fixture", "--json"}, "", "", "InvalidAskArgs", 2, false},
		{"conflict", []string{"prompt", "--resume", "last", "--json"}, "", "", "InvalidAskArgs", 2, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			args := append([]string{"-test.run=^TestAskProcess$", "--", "ask", "--no-save"}, tc.args...)
			cmd := exec.Command(os.Args[0], args...)
			cmd.Dir = repo
			cmd.Env = append(os.Environ(), "GX_HOME="+storage, "GX_ASK_CHILD=1", "GX_PROVIDER=chat", "GX_MODEL=fixture", "GX_API_KEY=fixture", "GX_TEST_FINAL_REPLY=ok", "GX_TEST_EXPECT_PROMPT="+tc.want)
			cmd.Stdin = strings.NewReader(tc.stdin)
			var out, diag bytes.Buffer
			cmd.Stdout, cmd.Stderr = &out, &diag
			_ = cmd.Run()
			var result struct {
				askResult
				Type string
			}
			if cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != tc.code || json.Unmarshal(out.Bytes(), &result) != nil ||
				result.Exit != tc.code || result.Error != tc.label || (diag.Len() > 0) != tc.diagnostic ||
				(tc.code == 0 && result.Final != "ok") || (tc.diagnostic && result.Type != "result") {
				t.Fatalf("status %v, stdout %.600s, stderr %.600s", cmd.ProcessState, out.String(), diag.String())
			}
		})
	}
	if _, err := os.Stat(storage); !os.IsNotExist(err) {
		t.Fatal("unexpected saved profile", err)
	}
}

func TestAskRecoversAfterFirstResponseTimeout(t *testing.T) {
	repo, storage := t.TempDir(), t.TempDir()
	if err := os.Mkdir(filepath.Join(repo, ".git"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "sample.txt"), []byte("from fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(storage, "settings.json"), []byte(`{"providers":{"local":{"protocol":"openai-chat-completions","base_url":"http://localhost/v1","auth":{"type":"none"},"timeouts":{"first_response_ms":60}}}}`), 0600); err != nil {
		t.Fatal(err)
	}
	for _, budget := range []string{"300000", "100"} {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestAskProcess$", "--", "ask", "--json", "--no-save", "inspect file")
		cmd.Dir = repo
		cmd.Env = append(os.Environ(), "GX_ASK_CHILD=1", "GX_HOME="+storage, "GX_MODEL=fixture", "GX_PROVIDER=local", "GX_MODE=auto", "GX_TEST_SLOW_HEADERS=1", "GX_TEST_RECOVERY_RETRY_BUDGET_MS="+budget)
		var diag bytes.Buffer
		cmd.Stderr = &diag
		raw, err := cmd.Output()
		cancel()
		var r askResult
		if json.Unmarshal(raw, &r) != nil || r.Recovery == nil {
			t.Fatalf("%s %s %v", raw, diag.String(), err)
		}
		if budget == "100" {
			if err == nil || r.Recovery.State != "failed" || r.Recovery.Attempt != 1 || len(r.Calls) != 1 {
				t.Fatal(r, err)
			}
			continue
		}
		if err != nil || r.Final != "Verified." || len(r.Calls) != 1 || r.Steps != 1 || r.Recovery.State != "recovered" || r.Recovery.Attempt != 2 || r.Recovery.Cause != "dropped" || len(r.Notices) != 2 || !strings.Contains(diag.String(), "local did not send a first response within 60 ms") {
			t.Fatal(r, err, diag.String())
		}
	}
}

func TestAskBlockedPromptNotice(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell fixture")
	}
	repo, storage := t.TempDir(), t.TempDir()
	t.Setenv("AI_AGENT", "")
	if err := os.WriteFile(filepath.Join(storage, "hooks.json"), []byte(`{"hooks":{"UserPromptSubmit":[{"hooks":[{"id":"guard","type":"command","command":"echo policy >&2; exit 2"}]}]}}`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(storage, "settings.json"), []byte(`{"experimental":{"hooks":true}}`), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := profile.ChangeHookTrust(context.Background(), storage, repo, true); err != nil {
		t.Fatal(err)
	}
	for _, enabled := range []bool{true, false} {
		settings := fmt.Sprintf(`{"experimental":{"hooks":%t}}`, enabled)
		settingsFile := filepath.Join(storage, "settings.json")
		if err := os.WriteFile(settingsFile, []byte(settings), 0600); err != nil {
			t.Fatal(err)
		}
		for _, flag := range []string{"--json", "--stream-events"} {
			args := []string{"-test.run=^TestAskProcess$", "--", "ask", "--no-save", flag}
			if !enabled {
				args = append(args, "--config", "experimental.hooks=on")
			}
			cmd := exec.Command(os.Args[0], append(args, "blocked")...)
			cmd.Dir = repo
			cmd.Env = append(os.Environ(), "GX_HOME="+storage, "GX_ASK_CHILD=1", "GX_PROVIDER=chat", "GX_MODEL=fixture", "GX_API_KEY=fixture", "GX_TEST_NO_HTTP=1")
			var stdout, stderr bytes.Buffer
			cmd.Stdout, cmd.Stderr = &stdout, &stderr
			_ = cmd.Run()
			var got struct {
				Exit    int `json:"exit_code"`
				Output  string
				Notices []struct{ Topic, Tone, Text string }
				Type    string
				Calls   []askCall `json:"tool_calls"`
			}
			lines := strings.Split(strings.TrimSpace(stdout.String()), "\n")
			if cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != 1 || json.Unmarshal([]byte(lines[len(lines)-1]), &got) != nil || got.Exit != 1 || got.Output != "" || len(got.Calls) != 0 || len(got.Notices) != 1 {
				t.Fatal(stdout.String(), stderr.String())
			}
			n := got.Notices[0]
			if n.Topic != "hooks" || n.Tone != "warning" || n.Text != "A hook blocked this prompt: policy" || strings.TrimSpace(stderr.String()) != "[notice] "+n.Text || flag == "--stream-events" && got.Type != "result" {
				t.Fatal(stdout.String(), stderr.String())
			}
		}
		if enabled {
			cmd := exec.Command(os.Args[0], "-test.run=^TestAskProcess$", "--", "ask", "--no-save", "--config", "experimental.hooks=off", "allowed")
			cmd.Dir = repo
			cmd.Env = append(os.Environ(), "GX_HOME="+storage, "GX_ASK_CHILD=1", "GX_PROVIDER=chat", "GX_BASE_URL=http://fixture", "GX_MODEL=fixture", "GX_TEST_FINAL_REPLY=allowed")
			if out, err := cmd.CombinedOutput(); err != nil || string(out) != "allowed" {
				t.Fatalf("%s %v", out, err)
			}
		}
		if raw, err := os.ReadFile(settingsFile); err != nil || string(raw) != settings {
			t.Fatalf("settings changed: %s %v", raw, err)
		}
	}
}

func TestResumeLegacyConversationAcrossProcesses(t *testing.T) {
	repo, storage := t.TempDir(), t.TempDir()
	if err := os.CopyFS(storage, os.DirFS("../../testdata/legacy-session")); err != nil {
		t.Fatal(err)
	}
	const id = "IerT7Kltrcr8"
	path := filepath.Join(storage, "sessions", id, "session.json")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var meta map[string]any
	if err = json.Unmarshal(raw, &meta); err != nil {
		t.Fatal(err)
	}
	meta["origin_workspace_root"], meta["workspace_root"] = repo, repo
	raw, err = json.Marshal(meta)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ target, prior, reply string }{{id, "CONV_FIRST_ANSWER", "first continuation"}, {"last", "first continuation", "second continuation"}} {
		ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
		cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestAskProcess$", "--", "ask", "--resume", tc.target, "--provider", "chat", "--json", "continue the conversation")
		cmd.Dir = repo
		cmd.Env = append(os.Environ(), "GX_ASK_CHILD=1", "GX_HOME="+storage, "GX_MODEL=fixture", "GX_BASE_URL=http://fixture", "GX_TEST_PRIOR_ASSISTANT="+tc.prior, "GX_TEST_FINAL_REPLY="+tc.reply)
		out, err := cmd.CombinedOutput()
		cancel()
		if err != nil || !strings.Contains(string(out), tc.reply) || !strings.Contains(string(out), id) {
			t.Fatalf("resume %s: %s (%v)", tc.target, out, err)
		}
	}
	page, err := session.SavedPage(storage, repo, true, 100, "")
	if err != nil || page.Count != 1 || page.Sessions[0].Turns != 4 {
		t.Fatalf("catalog after resume: %+v, %v", page, err)
	}
}

func TestAskNoticeLogLimits(t *testing.T) {
	var result askResult
	prefix := strings.Repeat("a", 1999)
	result.recordNotice("hooks", "warning", prefix+"é")
	for i := 0; i < 101; i++ {
		result.recordNotice("system", "neutral", "again")
	}
	if len(result.Notices) != 100 || result.NoticesDropped != 2 {
		t.Fatalf("retained %d notices, dropped %d", len(result.Notices), result.NoticesDropped)
	}
	if result.Notices[0] != (askNotice{"hooks", "warning", prefix}) || result.Notices[99] != (askNotice{"system", "neutral", "again"}) {
		t.Fatal("notice order, metadata, or UTF-8 truncation changed")
	}
}

func TestAskShellDeadline(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses POSIX shell commands")
	}
	for _, tc := range []struct {
		name, seconds      string
		explicit, finished bool
	}{
		{"command default", "+01", false, false}, {"tool override", "1", true, true}, {"immediate", "-0", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			args := map[string]any{"command": "sleep 2 && touch completed", "profile": "clean"}
			if tc.explicit {
				args["timeout_ms"] = 8000
			}
			raw, _ := json.Marshal(args)
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestAskProcess$", "--", "ask", "--timeout", tc.seconds, "--no-save", "--full-access", "--json", "inspect file")
			cmd.Dir = dir
			cmd.Env = append(os.Environ(), "GX_ASK_CHILD=1", "GX_PROVIDER=chat", "GX_MODEL=fixture", "GX_BASE_URL=http://fixture", "GX_API_KEY=fixture", "GX_HOME="+t.TempDir(), "GX_TEST_SHELL_ARGUMENTS="+string(raw))
			out, err := cmd.Output()
			var result askResult
			if err != nil || json.Unmarshal(out, &result) != nil || result.Final != "Verified." || len(result.Calls) != 1 {
				t.Fatalf("run: %s (%v)", out, err)
			}
			if _, err := os.Stat(filepath.Join(dir, "completed")); tc.finished && err != nil || !tc.finished && !os.IsNotExist(err) {
				t.Fatalf("command completion: %v; result %s", err, out)
			}
		})
	}
}

func TestAskMCPInventoryDiagnostics(t *testing.T) {
	repo, home := t.TempDir(), t.TempDir()
	if err := os.WriteFile(filepath.Join(home, "mcp.json"), []byte(`{"mcp":{},"mcpServers":{"ignored":{"command":"unused"}}}`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, ".mcp.json"), []byte(`{"mcpServers":{"first":{"command":"unused"},"evil\u001b]0;pwned\u0007":{"command":"unused"},"second server":{"command":"unused"},"hidden\u202e":{"command":"unused"}}}`), 0600); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"mcp", "list", "--json"}, {"ask", "--no-save", "--json", "hello"}} {
		cmd := exec.Command(os.Args[0], append([]string{"-test.run=^TestAskProcess$", "--"}, args...)...)
		cmd.Dir = repo
		cmd.Env = append(os.Environ(), "GX_HOME="+home, "GX_ASK_CHILD=1", "GX_PROVIDER=chat", "GX_API_KEY=fixture", "GX_MODEL=fixture", "GX_TEST_FINAL_REPLY=done")
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		out, err := cmd.Output()
		if err != nil || !json.Valid(out) || strings.ContainsAny(stderr.String(), "\x1b\x07\u202e") {
			t.Fatalf("%v: %v %q %q", args, err, out, stderr.String())
		}
		for _, want := range []string{`note: .mcp.json server 'evil\x1b]0;pwned\x07' was skipped: its name has a character gx won't print.`, `hidden\u{202e}`, `note: $GX_HOME/mcp.json server 'ignored' was skipped: the file has both "mcp" and "mcpServers"`} {
			if strings.Count(stderr.String(), want) != 1 {
				t.Fatalf("%v missing %q in %q", args, want, stderr.String())
			}
		}
		if strings.Contains(stderr.String(), "gx ask: skipped unapproved project MCP servers: first, second server. Approve with gx mcp approve <name> before retrying.") != (args[0] == "ask") {
			t.Fatal(stderr.String())
		}
	}
}
