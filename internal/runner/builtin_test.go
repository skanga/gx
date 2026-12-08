package runner

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestBuiltinLaunchHandoff(t *testing.T) {
	storage, root := t.TempDir(), t.TempDir()
	t.Setenv("VERCEL_TOKEN", "test-credential-not-for-argv")
	t.Setenv("GX_TEST_VERCEL_API_URL", "http://127.0.0.1:99")
	original := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = original })
	http.DefaultTransport = fixtureTransport(func(r *http.Request) (*http.Response, error) {
		if r.URL.Path != "/v2/user" {
			t.Fatalf("unexpected fixture request %s", r.URL.Path)
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"user":{"id":"usr","defaultTeamId":"t"}}`))}, nil
	})
	cfg, err := ReadConfig(storage)
	if !os.IsNotExist(err) {
		t.Fatal(err)
	}
	d := Destination{"vercel", "t", "slug", "p:one", "fx-sandbox", "usr", "2026-12-08T12:00:00Z"}
	if err := cfg.saveConsent(context.Background(), storage, root, nil, d); err != nil {
		t.Fatal(err)
	}
	cfg.Include = map[string][]string{root: {"special/file"}}
	cfg.BringBack = map[string][]string{filepath.Dir(root): {"out"}}
	cfg.Env = []string{"LANG", "TZ"}
	cfg.GraceMS = 9000
	cfg.VCPUs = 4
	cfg.Profiles = map[string][]string{"offline": {"--network", "deny-all"}}
	command := "printf '%s' '$HOME'; touch marker"
	for _, target := range []string{"remote", "isolated:offline"} {
		launch, err := cfg.Launch(context.Background(), nil, storage, root, root, target, command, 2350*time.Millisecond)
		if err != nil {
			t.Fatal(err)
		}
		if launch.Argv[1] != BuiltinSubcommand || strings.Contains(strings.Join(launch.Argv, " "), os.Getenv("VERCEL_TOKEN")) {
			t.Fatal("bad private process invocation")
		}
		run, err := parseBuiltin(launch.Argv[2:])
		if err != nil {
			t.Fatal(err)
		}
		key, err := consentKey(root, "usr")
		if err != nil {
			t.Fatal(err)
		}
		stateRoot, err := filepath.EvalSymlinks(storage)
		if err != nil {
			t.Fatal(err)
		}
		want := map[string]string{"--root": root, "--cwd": root, "--team": "t", "--project": "p:one", "--team-slug": "slug", "--project-name": "fx-sandbox", "--user-id": "usr", "--state": filepath.Join(stateRoot, "sandbox", "state", key), "--grace-ms": "9000", "--timeout-ms": "2350", "--vcpus": "4", "--token-sha256": fmt.Sprintf("%x", sha256.Sum256([]byte(os.Getenv("VERCEL_TOKEN"))))}
		for k, v := range want {
			if run.flags[k] != v {
				t.Errorf("wrong value for %s", k)
			}
		}
		if !slices.Equal(run.include, []string{"special/file"}) || !slices.Equal(run.bringBack, []string{"out"}) || run.command != command {
			t.Fatal("file selection or command changed")
		}
		if target == "remote" {
			if !slices.Equal(run.env, cfg.Env) || launch.PermissionPrefix != "@fx-placement:remote:p%3aone:" {
				t.Fatal("remote permission or environment")
			}
		} else if len(run.env) != 0 || run.flags["--profile"] != "offline" || !slices.Equal(run.profileArgs, cfg.Profiles["offline"]) || launch.PermissionPrefix != "@fx-placement:isolated/offline:p%3aone:" {
			t.Fatal("isolated permission or profile")
		}
		old := os.Getenv("VERCEL_TOKEN")
		t.Setenv("VERCEL_TOKEN", "rotated")
		var buf bytes.Buffer
		if code := RunBuiltin(launch.Argv[2:], &buf); code != 125 || buf.String() != "gx: did not run: the Vercel login changed during the call\n" {
			t.Fatalf("rotated login: %d %s", code, &buf)
		}
		t.Setenv("VERCEL_TOKEN", old)
	}
}
