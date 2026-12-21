package terminal

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"gx/internal/profile"
	"gx/internal/provider"
	"gx/internal/syntax"
)

func TestCredentialOnboarding(t *testing.T) {
	client := &provider.Client{Protocol: "local", Connection: &profile.ModProvider{
		Sends: []profile.ModSend{{Header: "Authorization", Env: "GX_TEST_ACCOUNT"}, {Header: "X-Team", Env: "GX_TEST_TEAM"}},
	}}
	term := Terminal{raw: true, Storage: t.TempDir(), NewProvider: func(string) *provider.Client { return client }}
	t.Setenv("GX_TEST_ACCOUNT", "")
	t.Setenv("GX_TEST_TEAM", "")
	t.Setenv("GX_TEST_SKIP_ONBOARDING", "false")
	check := func(want []string) {
		t.Helper()
		picker := term.credentialPicker(client)
		if picker == nil {
			t.Fatal("missing first-launch picker")
		}
		var actual []string
		for _, item := range picker.items {
			actual = append(actual, item.id)
		}
		if !slices.Equal(actual, want) {
			t.Fatalf("picker actions: %v", actual)
		}
		picker.selected = len(actual) - 1
		if rows := picker.welcomeRows(32, 2, syntax.Palette{}); !strings.Contains(rows[0], "Add an API key") || !strings.Contains(rows[1], "esc to set up later") {
			t.Fatal(rows)
		}
	}
	check([]string{"gateway", "codex", "grok", "gateway-key"})
	if err := os.WriteFile(filepath.Join(term.Storage, "settings.json"), []byte(`{"experimental":{"google":true}}`), 0600); err != nil {
		t.Fatal(err)
	}
	check([]string{"gateway", "google", "gemini-key", "codex", "grok", "gateway-key"})
	t.Setenv("GX_TEST_ACCOUNT", "fixture")
	if term.credentialPicker(client) != nil {
		t.Fatal("missing extra header triggered onboarding")
	}
	t.Setenv("GX_TEST_ACCOUNT", "")
	t.Setenv("GX_TEST_SKIP_ONBOARDING", "1")
	if term.credentialPicker(client) != nil {
		t.Fatal("ignored skip switch")
	}
}
