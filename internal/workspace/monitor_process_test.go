package workspace

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"gx/internal/model"
	"gx/internal/monitor"
)

func monitorAction(t *testing.T, w *Workspace, command string) *Action {
	t.Helper()
	args := map[string]any{"command": command, "yield_time_ms": 0}
	if supportsShellProfiles {
		args["profile"] = "clean"
	}
	raw, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}
	a, err := w.Prepare(context.Background(), model.Call{Name: "shell", Arguments: string(raw)})
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func monitorFixtureCommands(t *testing.T, w *Workspace) (watch, idle, fail string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		put(t, w, "watch.cmd", "@echo off\r\necho ready\r\n:wait\r\nif exist finish goto done\r\n>nul ping -n 2 127.0.0.1\r\ngoto wait\r\n:done\r\necho all done\r\nexit /b 7\r\n")
		return "watch.cmd", "ping -n 31 127.0.0.1 >nul", "echo broken 1>&2 & exit /b 42"
	}
	return "echo ready; while [ ! -f finish ]; do sleep 0.05; done; echo all done; exit 7",
		"exec sleep 30", "printf 'broken\\n' >&2; exit 42"
}

func TestMonitorManagedShell(t *testing.T) {
	w := testWorkspace(t)
	defer w.TerminateShellJobs()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	watch, _, _ := monitorFixtureCommands(t, w)
	process, err := monitorAction(t, w, watch).StartMonitor(ctx)
	if err != nil {
		t.Fatal(err)
	}
	cancel() // The monitor now belongs to the session.
	delta, end := process.Poll()
	if strings.ReplaceAll(delta, "\r\n", "\n") != "ready\n" || end != nil {
		t.Fatalf("startup output %q, end %v", delta, end)
	}
	var events monitor.Events
	events.Observe(delta, end, time.Now(), monitor.EventGap)
	if err := os.WriteFile(filepath.Join(w.Root, "finish"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for end == nil && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
		delta, end = process.Poll()
		events.Observe(delta, end, time.Now(), monitor.EventGap)
	}
	if end == nil || end.ExitCode == nil || *end.ExitCode != 7 || w.RunningShellJobs() {
		t.Fatal("monitor exit was not reaped", end)
	}
	delivered := false
	err = events.Deliver("ci", process.ID(), "", time.Now(), func(frame string) error {
		delivered = true
		if !strings.Contains(frame, "ready") || !strings.Contains(frame, "all done") || !strings.Contains(frame, "exited with code 7") {
			t.Fatal(frame)
		}
		return nil
	})
	if err != nil || !delivered {
		t.Fatalf("delivered %v, error %v", delivered, err)
	}
}

func TestMonitorStartupFailureAndCancellation(t *testing.T) {
	w := testWorkspace(t)
	defer w.TerminateShellJobs()
	_, idle, fail := monitorFixtureCommands(t, w)
	_, err := monitorAction(t, w, fail).StartMonitor(context.Background())
	if err == nil || !strings.Contains(err.Error(), "it exited with code 42. Its output:\nbroken") || w.RunningShellJobs() {
		t.Fatal(err)
	}
	a := monitorAction(t, w, idle)
	ctx, cancel := context.WithCancel(context.Background())
	timer := time.AfterFunc(100*time.Millisecond, cancel)
	defer timer.Stop()
	defer cancel()
	if _, err := a.StartMonitor(ctx); !errors.Is(err, context.Canceled) || w.RunningShellJobs() {
		t.Fatal(err)
	}
}

func TestMonitorExplicitStop(t *testing.T) {
	w := testWorkspace(t)
	defer w.TerminateShellJobs()
	ctx := context.Background()
	_, idle, _ := monitorFixtureCommands(t, w)
	m, err := monitorAction(t, w, idle).StartMonitor(ctx)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(map[string]string{"action": "stop", "session_id": m.ID()})
	action, err := w.Prepare(ctx, model.Call{Name: "shell", Arguments: string(raw)})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := action.Execute(ctx); err == nil || !strings.Contains(err.Error(), "is a monitor") {
		t.Fatal(err)
	}
	if err := m.Stop(ctx); err != nil || w.RunningShellJobs() {
		t.Fatalf("stop: %v, running: %v", err, w.RunningShellJobs())
	}
}
