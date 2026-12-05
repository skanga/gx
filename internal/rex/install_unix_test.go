//go:build linux || darwin

package rex

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

const fixtureCLI = `#!/bin/sh
case "$1 $2" in
  'block call')
    verdict='"untrusted_reason":"no_rule"'
    if test -f "$XDG_CONFIG_HOME/rex/gx.lua" && test -e "$XDG_CONFIG_HOME/reloaded"; then verdict='"trusted":true'; fi
    printf '{"records":[{"owner":{"pid":%s},%s}]}' "$PPID" "$verdict";;
  'config check')
    grep -q BROKEN "$3" && exit 1
    if test -f "$XDG_CONFIG_HOME/reject"; then grep -qF 'require("gx")' "$3" && exit 1; fi
    exit 0;;
  'config reload') touch "$XDG_CONFIG_HOME/reloaded";;
esac
`

func TestRuleInstaller(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("Rex integration is disabled as root")
	}
	for _, name := range []string{"fresh", "existing", "broken", "read-only", "foreign", "user-line", "rejected", "user-removed", "concurrent", "workspace-bin"} {
		t.Run(name, func(t *testing.T) {
			work, storage, xdg, bin := t.TempDir(), t.TempDir(), t.TempDir(), t.TempDir()
			if name == "workspace-bin" {
				bin = work
			}
			t.Setenv("XDG_CONFIG_HOME", xdg)
			t.Setenv("REX_BIN_DIR", bin)
			t.Setenv("REX_BLOCK", "block:1")
			t.Setenv("REX_SERVER", "unix:///tmp/fixture")
			write := func(path, text string, mode os.FileMode) {
				t.Helper()
				if err := os.WriteFile(path, []byte(text), mode); err != nil {
					t.Fatal(err)
				}
			}
			read := func(path string) string {
				t.Helper()
				b, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				return string(b)
			}
			write(filepath.Join(bin, "rex"), fixtureCLI, 0700)
			cfg := filepath.Join(xdg, "rex")
			if err := os.Mkdir(cfg, 0700); err != nil {
				t.Fatal(err)
			}
			initPath, module := filepath.Join(cfg, "init.lua"), filepath.Join(cfg, "gx.lua")
			text := "-- mine\r\n"
			if name == "broken" {
				text = "-- BROKEN\n"
			}
			if name == "user-line" {
				text = `  require 'gx' -- my choice`
			}
			if name != "fresh" {
				write(initPath, text, 0600)
			}
			if name == "read-only" {
				if err := os.Chmod(initPath, 0400); err != nil {
					t.Fatal(err)
				}
			}
			if name == "foreign" {
				write(module, "-- mine", 0600)
			}
			priorModule := moduleHeader + "\n-- previous version"
			if name == "rejected" {
				write(module, priorModule, 0600)
				write(filepath.Join(xdg, "reject"), "", 0600)
			}
			run := func() bool {
				return Install(context.Background(), storage, work, filepath.Join(storage, "session-files"))
			}
			if name == "concurrent" {
				var wg sync.WaitGroup
				results := make(chan bool, 3)
				for range 3 {
					wg.Add(1)
					go func() { defer wg.Done(); results <- run() }()
				}
				wg.Wait()
				close(results)
				n := 0
				for added := range results {
					if added {
						n++
					}
				}
				if n != 1 || strings.Count(read(initPath), requireLine) != 1 {
					t.Fatal("duplicate or missing installation", n)
				}
				return
			}
			added := run()
			switch name {
			case "fresh", "existing", "user-removed":
				if !added || !strings.HasPrefix(read(module), moduleHeader) {
					t.Fatal("rule not installed")
				}
				if name == "user-removed" {
					write(initPath, text, 0600)
					os.Remove(filepath.Join(xdg, "reloaded"))
					if run() || read(initPath) != text {
						t.Fatal("user deletion overwritten")
					}
					return
				}
				write(filepath.Join(storage, "settings.json"), `{"rex_resume_rule":false}`, 0600)
				run()
				if _, err := os.Stat(module); !os.IsNotExist(err) {
					t.Fatal("module remains", err)
				}
				if name == "fresh" {
					if _, err := os.Stat(initPath); !os.IsNotExist(err) {
						t.Fatal("created init remains", err)
					}
				} else if read(initPath) != text {
					t.Fatal("changed user's init")
				}
			default:
				if added || read(initPath) != text {
					t.Fatal("unexpected edit")
				}
				switch name {
				case "rejected":
					if read(module) != priorModule || !strings.Contains(read(filepath.Join(storage, "rex", "state.json")), `"gave_up":[`) {
						t.Fatal("rollback lost prior module or state")
					}
				case "foreign":
					if read(module) != "-- mine" {
						t.Fatal("foreign module overwritten")
					}
				default:
					if _, err := os.Stat(module); !os.IsNotExist(err) {
						t.Fatal("unexpected module", err)
					}
				}
			}
		})
	}
}

func TestRexCancellation(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rex")
	if err := os.WriteFile(path, []byte("#!/bin/sh\nsleep 30 & wait\n"), 0700); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 80*time.Millisecond)
	defer cancel()
	start := time.Now()
	if _, ok := (client{executable: path}).run(ctx); ok || time.Since(start) > 2*time.Second {
		t.Fatal("Rex cancellation failed")
	}
}

func TestOwnRecord(t *testing.T) {
	tests := []struct {
		body string
		want record
	}{
		{`{"records":[]}`, missing},
		{`{"records":[{"owner":{"pid":2},"trusted":true}]}`, missing},
		{`{"records":[{"owner":{"pid":1},"trusted":true}]}`, trusted},
		{`{"records":[{"owner":{"pid":1},"untrusted_reason":"no_rule"},{"owner":{"pid":1},"trusted":true}]}`, noRule},
		{`{"records":[{"owner":{"pid":1},"trusted":true},{}]}`, other},
		{`{"records":[{"owner":{"pid":1},"untrusted_reason":"denied"}]}`, other},
		{`{"Records":[{"owner":{"pid":1},"trusted":true}]}`, other},
		{`{"records":[{"owner":{"pid":null}}]}`, other},
		{`{broken`, other},
		{strings.Repeat(" ", maxAnswer+1), other},
	}
	for _, tc := range tests {
		if got := ownRecord([]byte(tc.body), 1); got != tc.want {
			t.Errorf("record = %d, want %d", got, tc.want)
		}
	}
}

func TestRexExecutableChecks(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("Rex integration is disabled as root")
	}
	work, bin := t.TempDir(), t.TempDir()
	path := filepath.Join(bin, "rex")
	t.Setenv("REX_BIN_DIR", bin)
	t.Setenv("REX_SERVER", "unix:///server")
	t.Setenv("REX_BLOCK", "b")
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	if err := os.WriteFile(path, []byte("test"), 0700); err != nil {
		t.Fatal(err)
	}
	if _, ok := environment(work); !ok {
		t.Fatal("plain Rex was rejected")
	}
	for _, test := range []struct{ key, value string }{{"REX_BLOCK", "bad block"}, {"REX_BLOCK", strings.Repeat("b", 129)}, {"REX_SERVER", "tcp://remote"}, {"REX_BIN_DIR", "relative"}} {
		t.Run(test.key, func(t *testing.T) {
			t.Setenv(test.key, test.value)
			if _, ok := environment(work); ok {
				t.Fatal("accepted invalid environment")
			}
		})
	}
	for _, mode := range []os.FileMode{0600, 0775} {
		if err := os.Chmod(path, mode); err != nil {
			t.Fatal(err)
		}
		if _, ok := environment(work); ok {
			t.Fatalf("accepted Rex with mode %o", mode)
		}
	}
	if err := os.Rename(path, path+".real"); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path+".real", 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(path+".real", path); err != nil {
		t.Fatal(err)
	}
	if _, ok := environment(work); ok {
		t.Fatal("accepted symlinked Rex")
	}
}
