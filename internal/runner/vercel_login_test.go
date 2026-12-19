package runner

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestLoginFile(t *testing.T) {
	for _, tc := range []struct {
		data string
		want error
	}{
		{`{"token":"test"}`, nil},
		{`{"token":"test","expiresAt":null}`, nil},
		{`{"token":"test","expiresAt":161}`, nil},
		{`{"token":"test","expiresAt":160}`, errExpiredLogin},
		{`{"token":"test","expiresAt":-1}`, errExpiredLogin},
		{`{"token":"test","expiresAt":160.5}`, errNoLogin},
		{`{"token":"test","expiresAt":"190"}`, errNoLogin},
		{`{"Token":"test"}`, errNoLogin},
		{`{"token":"test","token":"other"}`, errNoLogin},
		{`{"token":"a b"}`, errNoLogin},
		{`{"token":"` + strings.Repeat("a", 4097) + `"}`, errNoLogin},
		{`{"token":"test"}` + strings.Repeat(" ", 64<<10), errNoLogin},
	} {
		if _, got := readLoginFile(strings.NewReader(tc.data), time.Unix(100, 0)); got != tc.want {
			t.Errorf("input length %d: got %v, want %v", len(tc.data), got, tc.want)
		}
	}
}

func TestVercelLoginSourcePriority(t *testing.T) {
	home, xdg := t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_DATA_HOME", xdg)
	t.Setenv("VERCEL_TOKEN", "")
	write := func(dir, data string) {
		t.Helper()
		dir = filepath.Join(dir, "com.vercel.cli")
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "auth.json"), []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	check := func(want error) {
		t.Helper()
		if _, got := loadVercelLogin(time.Now()); got != want {
			t.Fatalf("got %v, want %v", got, want)
		}
	}
	check(errNoLogin)
	write(filepath.Join(home, ".local", "share"), `{"token":"test"}`)
	check(nil)
	write(xdg, "broken")
	check(errNoLogin)
	write(xdg, `{"token":"test","expiresAt":1}`)
	check(errExpiredLogin)
	t.Setenv("VERCEL_TOKEN", "other")
	check(nil)
	t.Setenv("VERCEL_TOKEN", "invalid token")
	check(errNoLogin)
}
