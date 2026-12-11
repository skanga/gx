package googleauth

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestNativeGoogleSessionKeychain(t *testing.T) {
	if os.Getenv("GITHUB_ACTIONS") != "true" && os.Getenv("GX_TEST_KEYCHAIN") != "1" {
		t.Skip("set GX_TEST_KEYCHAIN=1 to exercise the current user's macOS Keychain")
	}
	t.Setenv("GX_DISABLE_KEYCHAIN", "")
	path := filepath.Join(t.TempDir(), SessionFile)
	ctx := context.Background()
	t.Cleanup(func() {
		if _, err := keychainRecord(ctx, path, "delete", nil); err != nil {
			t.Error(err)
		}
	})
	if !sessionInKeychain(path) {
		t.Fatal("new session did not select Keychain")
	}
	for _, data := range [][]byte{bytes.Repeat([]byte("sample"), 4096), []byte("updated ü")} {
		if err := writeKeychainRecord(ctx, path, data); err != nil {
			t.Fatal(err)
		}
		if has, err := keychainPresence(ctx, path); !has || err != nil {
			t.Fatalf("presence = %v, %v", has, err)
		}
	}
	if _, err := keychainRecord(ctx, path, "delete", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := keychainRecord(ctx, path, "read", nil); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("read after delete = %v", err)
	}
	// Exercise the public session lookup and logout against an isolated profile.
	seed := refreshFixture(t)
	record, err := loadRecord(seed)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("GX_DISABLE_KEYCHAIN", "")
	t.Setenv("GX_HOME", filepath.Dir(path))
	if err := writeRecord(ctx, path, record); err != nil {
		t.Fatal(err)
	}
	if email, err := ConnectedEmail(); err != nil || email != "a@example.test" {
		t.Fatalf("saved account = %q, %v", email, err)
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("unexpected session file, stat = %v", err)
	}
	if _, err := Logout(ctx); err != nil {
		t.Fatal(err)
	}
	if has, err := HasSession(); has || err != nil {
		t.Fatalf("presence after logout = %v, %v", has, err)
	}
	if err := os.WriteFile(path, []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	if sessionInKeychain(path) {
		t.Fatal("existing file session selected Keychain")
	}
}
