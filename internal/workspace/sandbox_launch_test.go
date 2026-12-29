package workspace

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"gx/internal/model"
	"gx/internal/runner"
)

func TestSandboxPermissionCommand(t *testing.T) {
	w := testWorkspace(t)
	storage := filepath.Dir(w.hookTrustPath)
	if err := os.Mkdir(filepath.Join(storage, "sandbox"), 0700); err != nil {
		t.Fatal(err)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cfg := runner.Config{Provider: []string{exe}}
	const command = "echo same-command"
	call := func(target, cwd string) (*Action, error) {
		args, err := json.Marshal(map[string]string{"action": "run", "command": command, "runner": target, "cwd": cwd})
		if err != nil {
			t.Fatal(err)
		}
		return w.Prepare(context.Background(), model.Call{Name: "shell", Arguments: string(args)})
	}
	if _, err := call("remote", w.Root); err == nil {
		t.Fatal("accepted a runner while sandbox execution was off")
	}
	w.sandbox = &cfg
	local, err := call("local", w.Root)
	if err != nil {
		t.Fatal(err)
	}
	localKey, _, _ := local.PermissionCommand()
	for _, tc := range []struct{ rule, prefix string }{
		{"remote", "@fx-placement:remote:provider:"}, {"isolated", "@fx-placement:isolated/default:provider:"},
		{"isolated:media", "@fx-placement:isolated/media:provider:"},
	} {
		cfg.Rules = []runner.Rule{{Command: "*", Runner: tc.rule}}
		a, err := call("remote", w.Root)
		if err != nil {
			t.Fatal(err)
		}
		id, execution, ok := a.PermissionCommand()
		if !ok || id != tc.prefix+command || id == localKey || execution != "foreground" {
			t.Fatalf("unexpected permission identity %q %q %v", id, execution, ok)
		}
	}
	for _, target := range []string{"REMOTE", "null", "isolated", ""} {
		if _, err := call(target, w.Root); err == nil {
			t.Errorf("accepted explicit runner %q", target)
		}
	}
	if _, err := call("remote", storage); err == nil || !strings.Contains(err.Error(), "cwd inside the workspace") {
		t.Fatalf("outside cwd: %v", err)
	}
}

func TestInterruptForegroundSandbox(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("provider fixture uses POSIX signal traps")
	}
	// Some shells defer TERM traps until the foreground sleep returns.
	// Keep that wait well inside the one-second shutdown grace period.
	checkForegroundSandboxInterrupt(t, []string{"/bin/sh", "-c",
		`trap 'echo stopped > acknowledged; exit 0' TERM
        echo ready > ready
        while :; do sleep 0.1; done`})
}

func checkForegroundSandboxInterrupt(t *testing.T, provider []string) {
	t.Helper()
	w := testWorkspace(t)
	if err := os.Mkdir(filepath.Join(filepath.Dir(w.hookTrustPath), "sandbox"), 0700); err != nil {
		t.Fatal(err)
	}
	w.sandbox = &runner.Config{GraceMS: 1000, Provider: provider}
	action, err := w.Prepare(context.Background(), model.Call{Name: "shell", Arguments: `{"command":"wait","runner":"remote","yield_time_ms":10000}`})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { _, err := action.Execute(ctx); done <- err }()
	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, err := os.Stat(filepath.Join(w.Root, "ready")); err == nil {
			break
		}
		select {
		case err := <-done:
			t.Fatalf("provider exited before readiness: %v", err)
		default:
		}
		if time.Now().After(deadline) {
			t.Fatal("provider did not start")
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	select {
	case err := <-done:
		if err != context.Canceled {
			t.Fatalf("interrupt returned %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("provider did not stop")
	}
	if _, err := os.Stat(filepath.Join(w.Root, "acknowledged")); err != nil {
		t.Fatalf("provider did not acknowledge interrupt: %v", err)
	}
}

func TestEscalateSandboxStop(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("provider fixture uses POSIX signal traps")
	}
	checkSandboxStopEscalation(t, []string{"/bin/sh", "-c",
		`trap 'echo received > stopping' TERM
		echo ready > ready
		while :; do sleep 0.1; done`})
}

func checkSandboxStopEscalation(t *testing.T, provider []string) {
	t.Helper()
	w := testWorkspace(t)
	if err := os.Mkdir(filepath.Join(filepath.Dir(w.hookTrustPath), "sandbox"), 0700); err != nil {
		t.Fatal(err)
	}
	w.sandbox = &runner.Config{GraceMS: 10000, Provider: provider}
	action, err := w.Prepare(context.Background(), model.Call{Name: "shell", Arguments: `{"command":"wait","runner":"remote","yield_time_ms":1}`})
	if err != nil {
		t.Fatal(err)
	}
	out, err := action.Execute(context.Background())
	var result struct {
		ID string `json:"session_id"`
	}
	if err != nil || json.Unmarshal([]byte(out), &result) != nil || result.ID == "" {
		t.Fatalf("start returned %q, %v", out, err)
	}
	job := w.jobs.get(result.ID)
	defer job.stop(context.Background(), true)
	waitMarker := func(name string) {
		t.Helper()
		deadline := time.Now().Add(4 * time.Second)
		for {
			if _, err := os.Stat(filepath.Join(w.Root, name)); err == nil {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("provider did not create %s", name)
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	waitMarker("ready")
	cooperative := make(chan error, 1)
	go func() { cooperative <- job.stop(context.Background(), false) }()
	waitMarker("stopping")
	stop := func() string {
		t.Helper()
		args, _ := json.Marshal(map[string]any{"action": "stop", "session_id": result.ID, "force": true})
		a, err := w.Prepare(context.Background(), model.Call{Name: "shell", Arguments: string(args)})
		if err != nil {
			t.Fatal(err)
		}
		out, err := a.Execute(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	const notice = "the remote command may still run in the sandbox"
	if out := stop(); !strings.Contains(out, notice) {
		t.Fatalf("missing force stop notice: %s", out)
	}
	if err := <-cooperative; err != nil {
		t.Fatal(err)
	}
	if out := stop(); strings.Contains(out, notice) {
		t.Fatalf("repeated force stop notice: %s", out)
	}
}
