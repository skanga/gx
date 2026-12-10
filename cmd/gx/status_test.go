package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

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
	root, err := filepath.EvalSymlinks(repo)
	if err != nil {
		t.Fatal(err)
	}
	if json.Unmarshal([]byte(raw), &result) != nil || result.Kind != "status" || result.Model != "saved-model" || result.Origin != "settings" || result.Mode != "ask" || result.Workspace != root || result.Steps != 7 || result.Turns == nil || *result.Turns != 0 || strings.Contains(raw, `"session_saved"`) || strings.Contains(raw, `"session":`) {
		t.Fatal(raw)
	}
	h := result.MCP
	if h.ConnectionCheck != "not_checked" || len(h.Servers) != 1 || len(h.Issues) != 1 {
		t.Fatal(raw)
	}
	server := h.Servers[0]
	if !server.Required || server.Connection != "not_checked" || server.Source != "workspace" || server.Admission == nil || *server.Admission != "pending" {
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

func TestStatusProviderModelDefaults(t *testing.T) {
	for _, tc := range []struct{ name, override, id, source string }{{"gateway", "", "google/gemini-4-neon", ""}, {"google", "", "gemini-4-neon", "Google"}, {"codex", "example", "example", "Codex subscription"}, {"grok", "example", "example", "Grok subscription"}} {
		cmd := exec.Command(os.Args[0], "-test.run=^TestAskProcess$", "--", "status", "--json")
		cmd.Dir = t.TempDir()
		cmd.Env = append(os.Environ(), "GX_ASK_CHILD=1", "GX_TEST_NO_HTTP=1", "GX_MODEL="+tc.override, "GX_PROVIDER="+tc.name, "GX_HOME="+t.TempDir())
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
