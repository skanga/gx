package main

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestProviderSelectionCLI(t *testing.T) {
	root, repo := t.TempDir(), t.TempDir()
	invoke := func(status int, override, endpoint string, args ...string) string {
		t.Helper()
		cmd := exec.Command(os.Args[0], append([]string{"-test.run=^TestAskProcess$", "--"}, args...)...)
		cmd.Env = append(os.Environ(), "GX_ASK_CHILD=1", "GX_MODELS_FIXTURE=1", "GX_HOME="+root, "GX_MODEL=", "GX_PROVIDER="+override, "GX_BASE_URL="+endpoint, "GX_API_KEY=fixture")
		cmd.Dir = repo
		out, _ := cmd.CombinedOutput()
		if cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != status {
			t.Fatalf("%v: %s", args, out)
		}
		return strings.TrimSpace(string(out))
	}
	const endpoint = "http://fixture/v1"
	if got := invoke(0, "", endpoint, "config", "get", "provider"); got != "chat" {
		t.Fatal(got)
	}
	invoke(0, "chat", endpoint, "provider", "codex")
	if got := invoke(0, "", endpoint, "ask", "--no-save", "--json", "hello"); !strings.Contains(got, `"model":"test-model"`) {
		t.Fatal(got)
	}
	for _, override := range []string{"chat", "codex"} {
		args := []string{"models", "--json"}
		if override == "codex" {
			args = append([]string{"--provider", "chat"}, args...)
		}
		got := invoke(0, override, endpoint, args...)
		if !strings.Contains(got, "local-model") {
			t.Fatal(got)
		}
	}
	invoke(1, "", "http://fixture/missing", "provider", "chat")
	invoke(2, "", endpoint, "config", "set", "provider", "chat")
	if got := invoke(0, "", endpoint, "config", "get", "provider"); got != "codex" {
		t.Fatal(got)
	}
	if got := invoke(0, "", endpoint, "provider", "codex"); !strings.Contains(got, "already selected") {
		t.Fatal(got)
	}
	invoke(0, "", endpoint, "provider", "chat")
	if got := invoke(0, "", endpoint, "config", "get", "provider"); got != "chat" {
		t.Fatal(got)
	}
}

func TestSelectConfiguredProviderWithWorkspaceModel(t *testing.T) {
	home, repo := t.TempDir(), t.TempDir()
	p := filepath.Join(home, "settings.json")
	cfg := fmt.Sprintf(`{"providers":{"remote":{"protocol":"openai-chat-completions","base_url":"https://unused.invalid","auth":{"type":"bearer","env":"GX_TEST_UNSET"}}},"workspaces":{%q:{"provider":"remote","models":{"remote":"workspace-model"}}}}`, repo)
	if err := os.WriteFile(p, []byte(cfg), 0600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestAskProcess$", "--", "provider", "remote")
	cmd.Dir = repo
	cmd.Env = append(os.Environ(), "GX_ASK_CHILD=1", "GX_HOME="+home, "GX_TEST_UNSET=")
	raw, err := cmd.CombinedOutput()
	if err != nil || string(raw) != "Provider set to remote.\n" {
		t.Fatalf("%v %s", err, raw)
	}
	raw, err = os.ReadFile(p)
	var saved struct {
		Provider   string
		Models     map[string]string
		Workspaces map[string]struct{ Models map[string]string }
	}
	if err != nil || json.Unmarshal(raw, &saved) != nil || saved.Provider != "remote" || saved.Models["remote"] != "workspace-model" || saved.Workspaces[repo].Models["remote"] != "workspace-model" {
		t.Fatalf("saved %s (%v)", raw, err)
	}
}

func TestFreshProfileProvider(t *testing.T) {
	for _, key := range []string{"GX_PROVIDER", "GX_BASE_URL", "GX_API_KEY", "OPENAI_API_KEY", "VERCEL_OIDC_TOKEN", "AI_GATEWAY_API_KEY"} {
		t.Setenv(key, "")
	}
	t.Setenv("GX_ASK_CHILD", "1")
	t.Setenv("GX_HOME", t.TempDir())
	for _, tc := range []struct{ key, value, provider string }{
		{"GX_API_KEY", "", "gateway"},
		{"GX_BASE_URL", "http://localhost/v1", "chat"},
		{"OPENAI_API_KEY", "fixture", "chat"},
	} {
		t.Run(tc.key, func(t *testing.T) {
			t.Setenv(tc.key, tc.value)
			cmd := exec.Command(os.Args[0], "-test.run=^TestAskProcess$", "--", "config", "get", "provider")
			out, err := cmd.CombinedOutput()
			if err != nil || strings.TrimSpace(string(out)) != tc.provider {
				t.Fatalf("provider = %q, %v", out, err)
			}
		})
	}
}
