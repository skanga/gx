package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"gx/internal/profile"
	"gx/internal/provider"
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
	if got := invoke(2, "", endpoint, "provider", "missing-name"); !strings.Contains(got, "unknown provider missing-name") || !strings.Contains(got, filepath.Join(root, "settings.json")) {
		t.Fatal(got)
	}
	if got := invoke(2, "", endpoint, "provider", "invalid/name"); !strings.Contains(got, "or a configured name") {
		t.Fatal(got)
	}

	if got := invoke(0, "", endpoint, "config", "get", "provider"); got != "chat" {
		t.Fatal(got)
	}
	invoke(0, "chat", endpoint, "provider", "CoDeX")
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

func TestProviderRejectsBrokenSettings(t *testing.T) {
	home := t.TempDir()
	t.Setenv("GX_HOME", home)
	t.Setenv("GX_ASK_CHILD", "1")
	path := filepath.Join(home, "settings.json")
	for _, tc := range []struct {
		settings string
		message  string
	}{
		{"{", "could not load settings"},
		{`{"providers":[]}`, "providers: this must be a JSON object"},
	} {
		if err := os.WriteFile(path, []byte(tc.settings), 0600); err != nil {
			t.Fatal(err)
		}
		for _, check := range []struct {
			args   []string
			status int
			want   string
		}{
			{[]string{"missing"}, 1, tc.message},
			{[]string{"gateway"}, 1, tc.message},
			{nil, 2, "usage: gx provider <name>"},
			{[]string{"bad/name"}, 2, "or a configured name"},
			{[]string{"--bad", "--help"}, 0, "Choose the model provider used by gx"},
		} {
			cmd := exec.Command(os.Args[0], append([]string{"-test.run=^TestAskProcess$", "--", "provider"}, check.args...)...)
			output, _ := cmd.CombinedOutput()
			if cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != check.status || !strings.Contains(string(output), check.want) || (check.status != 0 && strings.Count(string(output), "\n") != 1) {
				t.Fatalf("provider %v with %q: %s (%v)", check.args, tc.settings, output, cmd.ProcessState)
			}
			if data, err := os.ReadFile(path); err != nil || string(data) != tc.settings {
				t.Fatalf("settings changed after provider %v: %q (%v)", check.args, data, err)
			}
		}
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

func TestSubscriptionLoginActivatesOnlyVerifiedModel(t *testing.T) {
	root := t.TempDir()
	body := `{"models":[]}`
	client := &provider.Client{Protocol: "codex", AuthPath: filepath.Join(root, "codex-auth.json"), HTTP: &http.Client{Transport: editorTransport(func(r *http.Request) (*http.Response, error) {
		if r.Header.Get("Authorization") != "Bearer fixture" {
			t.Fatal("missing subscription credential on catalog request")
		}
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body)), Header: make(http.Header)}, nil
	})}}
	signIn := func(context.Context) error {
		return os.WriteFile(client.AuthPath, []byte(`{"access_token":"fixture","refresh_token":"refresh","account_id":"account","expires_at":"2099-01-01T00:00:00Z"}`), 0600)
	}
	if err := signIn(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := profile.SelectProvider(root, "chat", "chat:test", "before"); err != nil {
		t.Fatal(err)
	}
	if notice, err := activateLogin(context.Background(), root, "gateway", client); err == nil || notice != "" {
		t.Fatal("accepted an empty catalog")
	}
	if got, err := profile.SelectedProvider(root); err != nil || got != "chat" {
		t.Fatalf("provider after failure = %q, %v", got, err)
	}
	for _, id := range []string{"first", "replacement"} {
		body = fmt.Sprintf(`{"models":[{"slug":%q,"visibility":"list","supported_in_api":true},{"slug":"gpt-5.6-luna","visibility":"list","supported_in_api":true}]}`, id)
		notice, err := activateLogin(context.Background(), root, "gateway", client)
		if err != nil {
			t.Fatal(err)
		}
		wantNotice := ""
		if id == "first" {
			wantNotice = "New chats now use Codex with first. To go back, run gx provider chat."
		}
		if notice != wantNotice {
			t.Fatalf("switch notice = %q, want %q", notice, wantNotice)
		}
		if got, err := profile.SelectedProvider(root); err != nil || got != "codex" {
			t.Fatalf("provider = %q, %v", got, err)
		}
		if got, err := profile.Model(root, client.ConnectionID()); err != nil || got != id {
			t.Fatalf("model = %q, want %q, error %v", got, id, err)
		}
	}
	if err := os.Remove(client.AuthPath); err != nil {
		t.Fatal(err)
	}
	body = `{"models":[{"slug":"gpt-5.6-luna","visibility":"list","supported_in_api":true}]}`
	id, reused, err := client.PrepareSelection(context.Background(), root, "gateway", signIn)
	if err != nil || reused || id != "gpt-5.6-luna" {
		t.Fatalf("selection after reauthentication = %q, reused %t, error %v", id, reused, err)
	}
}

func TestProviderReusesDefaultGatewayModel(t *testing.T) {
	root := t.TempDir()
	settings := []byte(`{"models":{"gateway":"saved/model"}}`)
	path := filepath.Join(root, "settings.json")
	if err := os.WriteFile(path, settings, 0600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestAskProcess$", "--", "provider", "gateway")
	cmd.Env = append(os.Environ(), "GX_ASK_CHILD=1", "GX_HOME="+root, "GX_BASE_URL=", "OPENAI_API_KEY=", "GX_API_KEY=", "VERCEL_OIDC_TOKEN=", "AI_GATEWAY_API_KEY=unavailable", "GX_MODELS_FIXTURE=1", "GX_GATEWAY_BASE_URL=http://localhost:9876")
	out, err := cmd.CombinedOutput()
	if err != nil || string(out) != "Gateway is already selected.\n" {
		t.Fatalf("%v: %s", err, out)
	}
	if after, err := os.ReadFile(path); err != nil || string(after) != string(settings) {
		t.Fatalf("selection rewrote preferences: %s (%v)", after, err)
	}
}
