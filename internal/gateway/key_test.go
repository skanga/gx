package gateway

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"testing"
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
		got, _, err := ResolveCredential(context.Background())
		if err != nil || got != want {
			t.Fatal("unexpected Gateway credential resolution", err)
		}
	}
	check("")
	if _, err := StoreKey(func() ([]byte, error) { return []byte("stored-fixture"), nil }); err != nil {
		t.Fatal(err)
	}
	check("stored-fixture")
	t.Setenv("AI_GATEWAY_API_KEY", "environment-fixture")
	check("environment-fixture")
	t.Setenv("VERCEL_OIDC_TOKEN", "oidc-fixture")
	check("oidc-fixture")
	t.Setenv("VERCEL_OIDC_TOKEN", "")
	t.Setenv("AI_GATEWAY_API_KEY", "")
	t.Setenv("GX_DISABLE_KEYCHAIN", "1")
	check("")
	t.Setenv("GX_DISABLE_KEYCHAIN", "")
	if runtime.GOOS != "windows" {
		path := filepath.Join(root, KeyFile)
		if err := os.Chmod(path, 0644); err != nil {
			t.Fatal(err)
		}
		if _, _, err := ResolveCredential(context.Background()); err == nil {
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
		if _, _, err := ResolveCredential(context.Background()); err == nil {
			t.Fatal("followed credential symlink")
		}
	}
}
