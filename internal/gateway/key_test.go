package gateway

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"
)

func TestStoredKeyResolution(t *testing.T) {
	if runtime.GOOS == "darwin" {
		t.Skip("uses the native Keychain")
	}
	root := t.TempDir()
	t.Setenv("GX_HOME", root)
	for _, name := range []string{"VERCEL_OIDC_TOKEN", "AI_GATEWAY_API_KEY", "GX_DISABLE_KEYCHAIN"} {
		t.Setenv(name, "")
	}
	check := func(want string) {
		t.Helper()
		got, err := RequestCredential(context.Background())
		if err != nil || got.Key != want {
			t.Fatal("unexpected Gateway credential resolution", err)
		}
	}
	check("")
	if _, err := StoreKey(context.Background(), func() ([]byte, error) { return []byte("stored fixture"), nil }); err != nil {
		t.Fatal(err)
	}
	check("stored fixture")
	t.Setenv("AI_GATEWAY_API_KEY", "environment-fixture")
	check("environment-fixture")
	t.Setenv("VERCEL_OIDC_TOKEN", "oidc-fixture")
	check("oidc-fixture")
	t.Setenv("VERCEL_OIDC_TOKEN", "")
	t.Setenv("AI_GATEWAY_API_KEY", "")
	login := filepath.Join(root, LoginFile)
	if err := os.WriteFile(login, []byte("invalid fixture record"), 0600); err != nil {
		t.Fatal(err)
	}
	check("stored fixture")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := RequestCredential(ctx); err != context.Canceled {
		t.Fatalf("cancelled credential lookup: %v", err)
	}
	if err := os.Remove(login); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GX_DISABLE_KEYCHAIN", "1")
	check("")
	t.Setenv("GX_DISABLE_KEYCHAIN", "")
	if runtime.GOOS != "windows" {
		path := filepath.Join(root, KeyFile)
		if err := os.Chmod(path, 0644); err != nil {
			t.Fatal(err)
		}
		if _, err := RequestCredential(context.Background()); err == nil {
			t.Fatal("accepted readable profile key")
		}
		if err := os.Rename(path, path+".target"); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(path+".target", 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(path+".target", path); err != nil {
			t.Fatal(err)
		}
		if _, err := RequestCredential(context.Background()); err == nil {
			t.Fatal("followed credential symlink")
		}
	}
}

func TestGeminiKeyResolutionAndLogout(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("GX_HOME", root)
	t.Setenv("GX_DISABLE_KEYCHAIN", "1")
	ctx := context.Background()
	dest, err := StoreGeminiKey(context.Background(), func() ([]byte, error) { return []byte("  gemini-fixture  "), nil })
	if err != nil || dest != "profile file" {
		t.Fatalf("save: %s %v", dest, err)
	}
	check := func(envKey, want, source string) {
		t.Helper()
		key, got, err := GeminiCredential(ctx, envKey)
		if err != nil || key != want || got != source {
			t.Fatalf("credential source %q, error %v", got, err)
		}
	}
	check("", "gemini-fixture", "stored API key")
	check("env-fixture", "env-fixture", "API key")
	if _, err := os.Stat(filepath.Join(root, KeyFile)); !os.IsNotExist(err) {
		t.Fatal("unexpected Gateway key")
	}
	if source, err := GeminiKeyStatus(ctx); err != nil || source != "stored API key" {
		t.Fatal(source, err)
	}
	for _, want := range []bool{true, false} {
		deleted, err := deleteGeminiKey(ctx)
		if deleted != want || err != nil {
			t.Fatal(deleted, err)
		}
	}
	check("", "", "missing")
}

func TestSaveGeminiKeyFromTerminal(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("GX_HOME", root)
	t.Setenv("GX_DISABLE_KEYCHAIN", "1")
	ctx := context.Background()
	if err := SaveGeminiKey(ctx, []byte("  example key  ")); err != nil {
		t.Fatal(err)
	}
	if err := SaveGeminiKey(ctx, []byte("  \r\n")); err == nil {
		t.Fatal("accepted invalid key")
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if err := SaveGeminiKey(cancelled, []byte("cancelled")); err != context.Canceled {
		t.Fatal(err)
	}
	key, source, err := GeminiCredential(ctx, "")
	if key != "example key" || source != "stored API key" || err != nil {
		t.Fatal("previous key was lost", err)
	}
}

func TestExactGatewayCredential(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("GX_HOME", root)
	t.Setenv("GX_DISABLE_KEYCHAIN", "1")
	t.Setenv("GX_TEST_OAUTH_ISSUER_URL", "")
	t.Setenv("VERCEL_OIDC_TOKEN", "oidc-fixture")
	t.Setenv("AI_GATEWAY_API_KEY", "env-fixture")
	ctx := context.Background()
	if err := saveDeviceLogin(ctx, deviceSession{Issuer: vercelIssuer, Client: "fixture", Access: "login-fixture", TeamID: "team", Expires: time.Now().Unix() + 3600}); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ source, key, team string }{
		{"ai_gateway_api_key", "env-fixture", ""}, {"fx_login", "login-fixture", "team"},
		{"stored_key", "", ""}, {"vercel_oidc_token", "oidc-fixture", ""}, {"google_subscription", "oidc-fixture", ""},
	} {
		t.Run(tc.source, func(t *testing.T) {
			if err := os.WriteFile(filepath.Join(root, "settings.json"), []byte(fmt.Sprintf(`{"credential_source":%q}`, tc.source)), 0600); err != nil {
				t.Fatal(err)
			}
			for _, refresh := range []bool{false, true} {
				auth, err := resolveCredential(ctx, refresh)
				if err != nil || auth.Key != tc.key || auth.Team != tc.team {
					t.Fatalf("unexpected authority from %s, refresh=%t: %v", auth.Source, refresh, err)
				}
			}
			if changed := StoredLoginChanged(ctx, "old"); changed != (tc.source == "fx_login") {
				t.Fatalf("login watcher changed=%t", changed)
			}
		})
	}
}

func TestRelativeCredentialHome(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("HOME-based config directory")
	}
	for _, key := range []string{"GX_HOME", "XDG_CONFIG_HOME", "VERCEL_OIDC_TOKEN", "AI_GATEWAY_API_KEY"} {
		t.Setenv(key, "")
	}
	t.Setenv("HOME", "relative")
	t.Setenv("GX_DISABLE_KEYCHAIN", "1")
	if path, err := ProfileKeyPath(KeyFile); err == nil || path != "" {
		t.Fatalf("resolved repository-relative credential path %q: %v", path, err)
	}
	if _, err := LocalCredentialStatus(); err == nil {
		t.Fatal("expected unavailable credential storage")
	}
	t.Setenv("AI_GATEWAY_API_KEY", "fixture")
	if key, _, err := LocalCredential(); err != nil || key != "fixture" {
		t.Fatalf("environment-only authentication failed: %v", err)
	}
	root := t.TempDir()
	t.Setenv("GX_HOME", root)
	if path, err := ProfileKeyPath(KeyFile); err != nil || path != filepath.Join(root, KeyFile) {
		t.Fatalf("absolute override: %q %v", path, err)
	}
}
