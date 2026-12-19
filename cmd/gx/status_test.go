package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"gx/internal/gateway"
	"gx/internal/mcp"
	"gx/internal/profile"
	"gx/internal/provider"
)

func TestStatusCLI(t *testing.T) {
	home, repo := filepath.Join(t.TempDir(), "profile"), t.TempDir()
	cwd := filepath.Join(repo, "sub")
	for _, dir := range []string{filepath.Join(repo, ".git"), cwd} {
		if err := os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	const endpoint = "https://person:secret@fixture.invalid/private-token?key=secret"
	run := func(model string, args ...string) (string, error) {
		cmd := exec.Command(os.Args[0], append([]string{"-test.run=^TestAskProcess$", "--"}, args...)...)
		cmd.Dir = cwd
		cmd.Env = append(os.Environ(), "GX_ASK_CHILD=1", "GX_HOME="+home, "GX_MODEL="+model, "GX_BASE_URL="+endpoint, "GX_API_KEY=secret", "GX_PROVIDER=chat", "GX_MODE=", "GX_MAX_AGENT_STEPS=7")
		raw, err := cmd.CombinedOutput()
		if strings.Contains(string(raw), "secret") || strings.Contains(string(raw), "private-token") {
			t.Fatal("status exposed credentials")
		}
		return string(raw), err
	}
	const id = "model\x1b[31m\x07"
	text, err := run(id, "status")
	if err != nil || !strings.Contains(text, `[status] model=model\x1b[31m\x07`) || strings.ContainsAny(text, "\x1b\x07") {
		t.Fatal(text, err)
	}
	if _, err := os.Stat(home); !os.IsNotExist(err) {
		t.Fatal("status created profile", err)
	}
	if err := os.WriteFile(filepath.Join(cwd, ".mcp.json"), []byte(`{"mcpServers":{"sample":{"command":"unavailable-command","args":["secret"],"required":true},"bad":{"type":"http","url":"http://example.com/mcp"}}}`), 0600); err != nil {
		t.Fatal(err)
	}
	client := provider.Client{Protocol: "chat", BaseURL: endpoint}
	if err := profile.SaveModel(home, client.ConnectionID(), "saved-model"); err != nil {
		t.Fatal(err)
	}
	if err := profile.SavePermissionMode(home, "ask"); err != nil {
		t.Fatal(err)
	}
	raw, err := run("", "status", "--json", "--json")
	if err != nil {
		t.Fatal(raw, err)
	}
	var result struct {
		Kind, Model, Workspace string
		Origin                 string `json:"model_origin"`
		Mode                   string `json:"permission_mode"`
		Steps                  int    `json:"agent_step_limit"`
		Turns                  *int   `json:"history_turns"`
		MCP                    mcp.Health
	}
	launchDirectory, err := filepath.EvalSymlinks(cwd)
	if err != nil {
		t.Fatal(err)
	}
	if json.Unmarshal([]byte(raw), &result) != nil || result.Kind != "status" || result.Model != "saved-model" || result.Origin != "settings" || result.Mode != "ask" || result.Workspace != launchDirectory || result.Steps != 7 || result.Turns == nil || *result.Turns != 0 || strings.Contains(raw, `"session_saved"`) || strings.Contains(raw, `"session":`) {
		t.Fatal(raw)
	}
	h := result.MCP
	if h.ConnectionCheck != "not_checked" || len(h.Servers) != 1 || len(h.Issues) != 1 {
		t.Fatal(raw)
	}
	server := h.Servers[0]
	if server.Required || server.Connection != "not_checked" || server.Source != "workspace" || server.Admission == nil || *server.Admission != "pending" {
		t.Fatal(server)
	}
	if _, err := os.Stat(filepath.Join(home, "sessions")); !os.IsNotExist(err) {
		t.Fatal("status opened session", err)
	}
	raw, err = run("", "status", "--jsno")
	if err == nil || !strings.Contains(raw, "did you mean --json?") {
		t.Fatal(raw, err)
	}
	raw, err = run("", "status", "--jsno", "--json")
	if err == nil || !json.Valid([]byte(raw)) || !strings.Contains(raw, "InvalidLocalSurfaceArgs") {
		t.Fatal(raw, err)
	}

}

func TestStatusModelEnvironmentWhitespace(t *testing.T) {
	home := t.TempDir()
	if err := os.WriteFile(filepath.Join(home, "settings.json"), []byte(`{"provider":"codex","models":{"codex":"saved"}}`), 0600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ raw, model, origin string }{
		{"  selected\t", "selected", "GX_MODEL"},
		{" \t ", "saved", "settings"},
	} {
		cmd := exec.Command(os.Args[0], "-test.run=^TestAskProcess$", "--", "status", "--json")
		cmd.Dir = t.TempDir()
		cmd.Env = append(os.Environ(), "GX_ASK_CHILD=1", "GX_HOME="+home, "GX_PROVIDER=  ", "GX_MODEL="+tc.raw)
		raw, err := cmd.CombinedOutput()
		var result map[string]any
		if err != nil || json.Unmarshal(raw, &result) != nil || result["model"] != tc.model || result["model_origin"] != tc.origin {
			t.Fatalf("%q: %v %s", tc.raw, err, raw)
		}
	}
}

func TestStatusProviderModelDefaults(t *testing.T) {
	for _, tc := range []struct{ name, override, id, source string }{{"gateway", "", "google/gemini-4-neon", ""}, {"google", "", "gemini-4-neon", "Google"}, {"codex", "example", "example", "Codex subscription"}, {"grok", "example", "example", "Grok subscription"}} {
		cmd := exec.Command(os.Args[0], "-test.run=^TestAskProcess$", "--", "status", "--json")
		cmd.Dir = t.TempDir()
		home := t.TempDir()
		if tc.name == "google" {
			enableGoogleExperiment(t, home)
		}
		cmd.Env = append(os.Environ(), "GX_ASK_CHILD=1", "GX_TEST_NO_HTTP=1", "GX_MODEL="+tc.override, "GX_PROVIDER="+tc.name, "GX_HOME="+home)
		raw, err := cmd.CombinedOutput()
		var data map[string]any
		if err != nil || json.Unmarshal(raw, &data) != nil {
			t.Fatalf("%s: %v %s", tc.name, err, raw)
		}
		source, _ := data["model_source"].(string)
		if data["model"] != tc.id || source != tc.source || data["provider_endpoint"] != nil || tc.override == "" && data["model_origin"] != "default" {
			t.Fatalf("%s: %s", tc.name, raw)
		}
	}
}

func TestStatusConfiguredProviderDoesNotProbeCredentials(t *testing.T) {
	home, repo := t.TempDir(), t.TempDir()
	const endpoint = "https://example.invalid/a%20b/v1///"
	for _, tc := range []struct {
		name, auth, token string
		ready             bool
	}{
		{"none", `{"type":"none"}`, "", true},
		{"missing bearer", `{"type":"bearer","env":"GX_TEST_STATUS_TOKEN"}`, " ", false},
		{"present bearer", `{"type":"bearer","env":"GX_TEST_STATUS_TOKEN"}`, "fixture", true},
		{"command", `{"type":"command","command":["unavailable-test-program"]}`, "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			settings := `{"provider":"local","models":{"local":"fixture"},"providers":{"local":{"protocol":"openai-chat-completions","base_url":"` + endpoint + `","headers":{"X-Org":{"env":"GX_TEST_STATUS_ORG"}},"auth":` + tc.auth + `}}}`
			if err := os.WriteFile(filepath.Join(home, profile.SettingsFile), []byte(settings), 0600); err != nil {
				t.Fatal(err)
			}
			cmd := exec.Command(os.Args[0], "-test.run=^TestAskProcess$", "--", "status", "--json")
			cmd.Dir = repo
			cmd.Env = append(os.Environ(), "GX_ASK_CHILD=1", "GX_TEST_NO_HTTP=1", "GX_HOME="+home, "GX_PROVIDER=", "GX_TEST_STATUS_ORG=", "GX_TEST_STATUS_TOKEN="+tc.token, "AI_GATEWAY_API_KEY=unrelated")
			raw, err := cmd.CombinedOutput()
			var got struct {
				Auth      string
				Source    string   `json:"model_source"`
				Endpoint  string   `json:"provider_endpoint"`
				Connected []string `json:"connected_providers"`
			}
			if err != nil || json.Unmarshal(raw, &got) != nil || got.Source != "local" || got.Endpoint != strings.TrimSuffix(endpoint, "/") {
				t.Fatalf("status: %v %s", err, raw)
			}
			if tc.ready && (got.Auth != "configured provider" || strings.Join(got.Connected, ",") != "local") || !tc.ready && (got.Auth != "missing" || len(got.Connected) != 0) {
				t.Fatalf("credential status: %+v", got)
			}
		})
	}
}

func TestStatusListsStoredSubscriptionAlongsideConfiguredProvider(t *testing.T) {
	root := t.TempDir()
	t.Setenv("GX_HOME", root)
	path := filepath.Join(root, "codex-auth.json")
	if err := os.WriteFile(path, []byte(`{"account_id":"sample","access_token":"fixture","refresh_token":"fixture","expires_at":"2099-01-01T00:00:00Z"}`), 0600); err != nil {
		t.Fatal(err)
	}
	client := &provider.Client{Protocol: "local", Connection: &profile.ModProvider{Name: "local"}}
	factory := func(id string) *provider.Client { return &provider.Client{Protocol: id, AuthPath: path} }
	snapshot := client.Status(factory)
	auth, ids, display := snapshot.Auth, snapshot.Connected, snapshot.ConnectedLabel
	if auth.Source != "configured provider" || strings.Join(ids, ",") != "local,codex" || display != "local, Codex" {
		t.Fatal(auth, ids, display)
	}
}

func TestInteractiveStatusConfiguredConnection(t *testing.T) {
	home, root := t.TempDir(), t.TempDir()
	repo := filepath.Join(root, "nested")
	if err := os.Mkdir(repo, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(root, ".git"), 0700); err != nil {
		t.Fatal(err)
	}
	settings := `{"provider":"local","models":{"local":"example"},"update_channel":"dev","providers":{"local":{"protocol":"openai-chat-completions","base_url":"https://example.invalid/test/v1","auth":{"type":"none"}}}}`
	if err := os.WriteFile(filepath.Join(home, profile.SettingsFile), []byte(settings), 0600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestAskProcess$", "--", "--full-access")
	cmd.Dir = repo
	cmd.Env = append(os.Environ(), "GX_ASK_CHILD=1", "GX_TEST_NO_HTTP=1", "GX_PROVIDER=", "GX_HOME="+home, "GX_MODEL=")
	cmd.Stdin = strings.NewReader("/status\n/quit\n")
	raw, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%v %s", err, raw)
	}
	for _, row := range []string{"Provider  local", "Endpoint  https://example.invalid/test/v1", "Connected  local", "Auth  configured provider", "Permissions  full access", "Ultrafast  not requested", "Updates  dev", "Build  stable"} {
		if !strings.Contains(string(raw), row) {
			t.Fatalf("missing %q in %s", row, raw)
		}
	}
}

func TestNestedLaunchUsesDirectoryPreferences(t *testing.T) {
	home, repo := t.TempDir(), t.TempDir()
	nested := filepath.Join(repo, "sub")
	for _, d := range []string{filepath.Join(repo, ".git"), nested} {
		if err := os.Mkdir(d, 0700); err != nil {
			t.Fatal(err)
		}
	}
	rootKey, err := filepath.EvalSymlinks(repo)
	if err != nil {
		t.Fatal(err)
	}
	nestedKey := filepath.Join(rootKey, "sub")
	cfg := map[string]any{"provider": "codex", "models": map[string]string{"codex": "test-model"}, "workspaces": map[string]any{
		rootKey: map[string]any{"effort": "low", "ultrafast_mode": false}, nestedKey: map[string]any{"effort": "high", "ultrafast_mode": true},
	}}
	raw, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, profile.SettingsFile), raw, 0600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		dir, key, effort string
		ultra            bool
	}{{repo, rootKey, "low", false}, {nested, nestedKey, "high", true}} {
		run := func(args ...string) string {
			t.Helper()
			cmd := exec.Command(os.Args[0], append([]string{"-test.run=^TestAskProcess$", "--"}, args...)...)
			cmd.Dir = tc.dir
			cmd.Env = append(os.Environ(), "GX_ASK_CHILD=1", "GX_HOME="+home, "GX_PROVIDER=", "GX_MODEL=", "GX_EFFORT=", "GX_MODELS_FIXTURE=1", "GX_API_KEY=fixture", "GX_BASE_URL=http://fixture/v1")
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("%v: %v %s", args, err, out)
			}
			return strings.TrimSpace(string(out))
		}
		var status struct {
			Workspace, Effort string
			Requested         bool `json:"ultrafast_requested"`
		}
		if err := json.Unmarshal([]byte(run("status", "--json")), &status); err != nil || status.Workspace != tc.key || status.Effort != tc.effort || status.Requested != tc.ultra {
			t.Fatalf("status for %s: %+v %v", tc.dir, status, err)
		}
		if got := run("config", "get", "effort"); got != tc.effort {
			t.Fatalf("config effort for %s = %s", tc.dir, got)
		}
		var reply askResult
		if err := json.Unmarshal([]byte(run("ask", "--no-ultrafast", "--no-save", "--json", "hello")), &reply); err != nil || reply.Final != tc.effort {
			t.Fatalf("provider effort for %s = %s (%v)", tc.dir, reply.Final, err)
		}
	}
}

func TestStatusMissingGatewayCredentials(t *testing.T) {
	for _, tc := range []struct{ source, want string }{
		{"", "Run gx login to sign in"},
		{"fx_login", "Run gx login to reconnect"},
		{"stored_key", "open /provider"},
		{"ai_gateway_api_key", "Set AI_GATEWAY_API_KEY before starting gx"},
		{"vercel_oidc_token", "Set VERCEL_OIDC_TOKEN before starting gx"},
	} {
		home := t.TempDir()
		if tc.source != "" {
			if _, err := profile.SetGatewayCredentialSource(home, tc.source); err != nil {
				t.Fatal(err)
			}
		}
		for _, format := range []string{"text", "json"} {
			args := []string{"-test.run=^TestAskProcess$", "--", "status"}
			if format == "json" {
				args = append(args, "--json")
			}
			cmd := exec.Command(os.Args[0], args...)
			cmd.Dir = t.TempDir()
			cmd.Env = []string{"HOME=" + t.TempDir(), "GX_HOME=" + home, "GX_ASK_CHILD=1", "PATH=" + os.Getenv("PATH")}
			raw, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("%v: %s", err, raw)
			}
			help := string(raw)
			if format == "json" {
				var result struct {
					Help string `json:"auth_help"`
				}
				if err := json.Unmarshal(raw, &result); err != nil {
					t.Fatal(err)
				}
				help = result.Help
			}
			if !strings.Contains(help, tc.want) {
				t.Fatalf("%s %s: %s", tc.source, format, help)
			}
		}
	}
}

func TestSavedGatewayTeamDiagnostics(t *testing.T) {
	home, repo := t.TempDir(), t.TempDir()
	const issuer = "http://127.0.0.1:8765"
	path := filepath.Join(home, "vercel-auth.json")
	for _, tc := range []struct {
		slug, want string
		expired    bool
	}{
		{"dev-team", "dev-team", false}, {"bad\x1b[2J", "team_one", true},
	} {
		expires := int64(4102444800)
		if tc.expired {
			expires = 1
		}
		data, err := json.Marshal(map[string]any{"issuer": issuer, "login_id": strings.Repeat("a", 32), "client_id": "fixture", "access_token": "private-access", "refresh_token": "private-refresh", "expires_at": expires, "team_id": "team_one", "team_slug": tc.slug})
		if err != nil {
			t.Fatal(err)
		}
		if err := gateway.WritePrivateFile(path, data); err != nil {
			t.Fatal(err)
		}
		before, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		for _, command := range []string{"status", "doctor"} {
			cmd := exec.Command(os.Args[0], "-test.run=^TestAskProcess$", "--", command, "--json")
			cmd.Dir = repo
			cmd.Env = append(os.Environ(), "GX_ASK_CHILD=1", "GX_HOME="+home, "GX_TEST_OAUTH_ISSUER_URL="+issuer, "GX_GATEWAY_BASE_URL="+issuer, "GX_PROVIDER=gateway", "GX_MODEL=fixture", "AI_GATEWAY_API_KEY=", "VERCEL_OIDC_TOKEN=")
			out, err := cmd.Output()
			if err != nil && command != "doctor" {
				t.Fatal(err)
			}
			var report struct {
				Team        string
				Refreshable bool `json:"auth_refreshable"`
				Expired     bool `json:"auth_expired"`
			}
			if json.Unmarshal(out, &report) != nil || report.Team != tc.want || !report.Refreshable || report.Expired != tc.expired || strings.Contains(string(out), "private-access") || strings.Contains(string(out), "private-refresh") {
				t.Fatalf("%s: unexpected auth metadata %+v", command, report)
			}
		}
		if saved, err := os.ReadFile(path); err != nil || string(saved) != string(before) {
			t.Fatal("diagnostic command modified the login", err)
		}
	}
}
