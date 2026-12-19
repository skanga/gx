package workspace

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"gx/internal/model"
	"gx/internal/testutil"
)

func TestBashStartupSnapshot(t *testing.T) {
	if !supportsShellProfiles {
		t.Skip("requires native Bash")
	}
	if _, err := exec.LookPath("/bin/bash"); err != nil {
		t.Skip("requires Bash")
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	dir := testutil.Workspace(t)
	shell := filepath.Join(home, "bash")
	// Pin the fixture's startup file even where /etc/profile overrides HOME.
	wrapper := `#!/bin/sh
if [ "$1" = "--login" ]; then
 shift
 export BASH_ENV="$HOME/.bash_profile"
fi
exec /bin/bash "$@"
`
	if err := os.WriteFile(shell, []byte(wrapper), 0700); err != nil {
		t.Fatal(err)
	}
	startup := `printf 'loaded\n' >> "$HOME/count"
alias snap_alias='printf alias-ok'
snap_fn() { printf function-ok; }
export GX_FIXTURE_EXPORT='before'
`
	path := filepath.Join(home, ".bash_profile")
	if err := os.WriteFile(path, []byte(startup), 0600); err != nil {
		t.Fatal(err)
	}
	cache := new(shellSnapshotCache)
	ctx := context.Background()
	run := func(command string) (string, error) {
		s, err := cache.acquire(ctx, shell, dir, cache.revision(shell))
		if err != nil {
			return "", err
		}
		if s.env == nil {
			t.Error("capture fell back to login")
			return "", nil
		}
		status, err := os.OpenFile(os.DevNull, os.O_WRONLY, 0)
		if err != nil {
			return "", err
		}
		defer status.Close()
		cmd := s.command(ctx, command, status)
		cmd.Dir = dir
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	var wg sync.WaitGroup
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			out, err := run("snap_alias; snap_fn; printf ':%s:%s' \"$GX_FIXTURE_EXPORT\" \"$PWD\"; cat; cd /; export GX_FIXTURE_EXPORT=leak")
			if err != nil || out != "alias-okfunction-ok:before:"+dir {
				t.Errorf("replay %q, %v", out, err)
			}
		}()
	}
	wg.Wait()
	if !cache.needsReview(shell, "snap_alias -a") || !cache.needsReview(shell, "echo $(snap_fn)") || cache.needsReview(shell, "snap_fn_suffix") {
		t.Fatal("unexpected alias or function review decision")
	}
	count := func(want int) {
		t.Helper()
		buf, err := os.ReadFile(filepath.Join(home, "count"))
		if err != nil || strings.Count(string(buf), "loaded\n") != want {
			t.Fatal(string(buf), err)
		}
	}
	count(1)
	before := cache.revision("")
	if err := os.WriteFile(path, []byte(strings.ReplaceAll(startup, "before", "changed")), 0600); err != nil {
		t.Fatal(err)
	}
	if before == cache.revision("") {
		t.Fatal("editing the startup file kept its approval revision")
	}
	if out, err := run(`echo "$GX_FIXTURE_EXPORT"`); err != nil || out != "changed\n" {
		t.Fatal(out, err)
	}
	count(2)
	cache.mu.Lock()
	cache.invalidateLocked()
	cache.invalidateLocked()
	cache.mu.Unlock()
	out, err := run("echo 'command stderr' >&2; exit 7")
	if e, ok := err.(*exec.ExitError); !ok || e.ExitCode() != 7 || out != "command stderr\n" {
		t.Fatal(out, err)
	}
	count(3)
}

func TestFailedStartupCaptureFallsBack(t *testing.T) {
	if !supportsShellProfiles {
		t.Skip("requires a native shell")
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	path := filepath.Join(home, "bash")
	// A startup file can terminate before the shell writes the capture markers.
	if err := os.WriteFile(path, []byte(`#!/bin/sh
case "$*" in
    *GXSNAP:*) echo capture >> "$HOME/calls"; exit 0;;
esac
echo run >> "$HOME/calls"
printf fallback-ok
`), 0700); err != nil {
		t.Fatal(err)
	}
	w := testWorkspace(t)
	defer w.CloseShellJobs()
	ctx := context.Background()
	for i := range 2 {
		a := &Action{Target: w.Root, workspace: w, shell: ShellRun{Action: "run", Profile: "user", ShellPath: path, Command: "pwd", Yield: time.Second}, args: map[string]string{"command": "pwd"}, shellEpoch: startupCache.revision(path)}
		out, err := w.jobs.start(ctx, a)
		if err != nil || !strings.Contains(out, "fallback-ok") {
			t.Fatal(out, err)
		}
		var result struct{ Notice string }
		if err := json.Unmarshal([]byte(out), &result); err != nil {
			t.Fatal(err)
		}
		ui := TakeShellStartupNotice()
		if i == 0 {
			if !strings.Contains(ui, "exited before reporting its state") || result.Notice != ui {
				t.Fatalf("terminal %q, result %q", ui, result.Notice)
			}
		} else if ui != "" || result.Notice != "" {
			t.Fatalf("repeated notice %q, %q", ui, result.Notice)
		}
	}
	if !startupCache.needsReview(path, "pwd") {
		t.Fatal("a failed capture should require review")
	}
	got, err := os.ReadFile(filepath.Join(home, "calls"))
	if err != nil || string(got) != "capture\nrun\nrun\n" {
		t.Fatal(string(got), err)
	}
}

func TestDefaultShellReviewsRedefinedCommand(t *testing.T) {
	if !supportsShellProfiles {
		t.Skip("requires a native shell")
	}
	w := testWorkspace(t)
	defer w.CloseShellJobs()
	ctx := context.Background()
	shell, err := loginShell(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ReloadShellStartup() })
	startupCache.mu.Lock()
	startupCache.current = &shellSnapshot{path: shell, files: startupFiles(shell, ""), names: map[string]struct{}{"pwd": {}}, env: childEnvironment(), replay: "pwd() { printf fixture-pwd; }"}
	startupCache.mu.Unlock()
	action, err := w.Prepare(ctx, model.Call{Name: "shell", Arguments: `{"command":"pwd"}`})
	if err != nil {
		t.Fatal(err)
	}
	if action.Routine || len(action.direct) != 0 {
		t.Fatal("redefined pwd bypassed shell review")
	}
	out, err := action.Execute(ctx)
	if err != nil || !strings.Contains(out, "fixture-pwd") {
		t.Fatal(out, err)
	}
}

// Exercise fallback at the job boundary so a duplicate command is visible on disk.
func TestShellSnapshotReplayRecovery(t *testing.T) {
	if !supportsShellProfiles {
		t.Skip("requires native shell profiles")
	}
	for _, name := range []string{"bash", "zsh"} {
		t.Run(name, func(t *testing.T) {
			binary, err := exec.LookPath(name)
			if err != nil {
				t.Skip(err)
			}
			dir := t.TempDir()
			t.Setenv("HOME", dir)
			shell := filepath.Join(dir, name)
			// Record full startups and bypass this host's login scripts.
			script := "#!/bin/sh\ncase \"$1\" in --login|-l) echo login >> \"$HOME/logins\"; shift;; esac\nexec \"$GX_SNAPSHOT_TEST_SHELL\" \"$@\"\n"
			t.Setenv("GX_SNAPSHOT_TEST_SHELL", binary)
			if err := os.WriteFile(shell, []byte(script), 0700); err != nil {
				t.Fatal(err)
			}
			w := testWorkspace(t)
			defer w.CloseShellJobs()
			ctx := context.Background()
			install := func(replay string) {
				ReloadShellStartup()
				startupCache.mu.Lock()
				startupCache.current = &shellSnapshot{path: shell, files: startupFiles(shell, ""), env: childEnvironment(), replay: replay}
				startupCache.dirty = false
				startupCache.mu.Unlock()
			}
			t.Cleanup(func() { ReloadShellStartup() })
			run := func(command string, want int) string {
				t.Helper()
				a := &Action{workspace: w, Target: w.Root, shell: ShellRun{Action: "run", Profile: "user", ShellPath: shell, Command: command, Yield: time.Second}, shellEpoch: startupCache.revision(shell)}
				out, err := w.jobs.start(ctx, a)
				var result struct {
					Code   *int `json:"exit_code"`
					Output string
				}
				if err != nil || json.Unmarshal([]byte(out), &result) != nil || result.Code == nil || *result.Code != want {
					t.Fatal(out, err)
				}
				return result.Output
			}
			command := "echo ran >> ran; echo done >&2"
			install("broken_function() {")
			for range 2 {
				if got := run(command, 0); got != "done\n" {
					t.Fatalf("output %q", got)
				}
			}
			if notice := TakeShellStartupNotice(); !strings.Contains(notice, "could not be restored") {
				t.Fatal(notice)
			}
			install("")
			run(command+"; exit 125", 125)
			run(command+"; unset __gx_snapshot_ready; exit 125", 125)
			for path, want := range map[string]string{filepath.Join(dir, "logins"): "login\nlogin\n", filepath.Join(w.Root, "ran"): strings.Repeat("ran\n", 4)} {
				got, err := os.ReadFile(path)
				if err != nil || string(got) != want {
					t.Fatalf("%s: %q, %v", path, got, err)
				}
			}
		})
	}
}

func TestCaptureStopsAtEndMarker(t *testing.T) {
	if !supportsShellProfiles {
		t.Skip("requires detached shell sessions")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	// The writer stays alive after reporting its state, as a login shell
	// with a blocking exit trap would.
	cmd := exec.Command("/bin/sh", "-c", "printf 'complete!'; exec sleep 30")
	data, reason := readStartupPayload(ctx, cmd, []byte("!"))
	if string(data) != "complete!" || reason != "" {
		t.Fatalf("payload %q, reason %q", data, reason)
	}
}

func TestSnapshotSectionMarkersAreWholeEntries(t *testing.T) {
	const tag = "GXSNAP:fixture:"
	for _, env := range []string{"", "PWD=/tmp\x00", "X=" + tag + "NAMES\x00"} {
		s := new(shellSnapshot)
		if !s.parsePayload(tag+"ENV\x00"+env+tag+"NAMES\x00"+tag+"REPLAY\x00"+"data\x00"+tag+"END\x00", tag) || s.env == nil || s.replay != "data" {
			t.Fatal(env)
		}
		if strings.HasPrefix(env, "X=") && (len(s.env) != 1 || s.env[0] != "X="+tag+"NAMES") {
			t.Fatal(s.env)
		}
	}
}

func TestStartupCaptureOutlivesCancelledWaiter(t *testing.T) {
	if !supportsShellProfiles {
		t.Skip("requires native shell profiles")
	}
	if _, err := exec.LookPath("/bin/bash"); err != nil {
		t.Skip(err)
	}
	dir := t.TempDir()
	shell := filepath.Join(dir, "bash")
	src := `#!/bin/sh
echo capture >> calls
while [ ! -f ready ]; do sleep .02; done
shift
exec /bin/bash "$@"
`
	if err := os.WriteFile(shell, []byte(src), 0700); err != nil {
		t.Fatal(err)
	}
	cache := new(shellSnapshotCache)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := cache.acquire(ctx, shell, dir, 0); err != context.Canceled {
		t.Fatal(err)
	}
	cache.mu.Lock()
	pending := cache.loading
	cache.mu.Unlock()
	if pending == nil {
		t.Fatal("cancelled caller did not leave a capture running")
	}
	if err := os.WriteFile(filepath.Join(dir, "ready"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	snapshot, err := cache.acquire(context.Background(), shell, dir, 0)
	if err != nil || snapshot.env == nil {
		t.Fatal("missing captured state", err)
	}
	calls, err := os.ReadFile(filepath.Join(dir, "calls"))
	if err != nil || string(calls) != "capture\n" {
		t.Fatal(string(calls), err)
	}
}
