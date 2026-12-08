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
	raw, err := json.Marshal(map[string]any{"command": command, "profile": "clean", "yield_time_ms": 0})
	if err != nil {
		t.Fatal(err)
	}
	a, err := w.Prepare(context.Background(), model.Call{Name: "shell", Arguments: string(raw)})
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func TestMonitorManagedShell(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell fixture")
	}
	w := testWorkspace(t)
	defer w.TerminateShellJobs()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	process, err := monitorAction(t, w, "printf 'ready\\n'; while [ ! -f finish ]; do sleep 0.05; done; printf 'all done\\n'; exit 7").StartMonitor(ctx)
	if err != nil {
		t.Fatal(err)
	}
	cancel() // The monitor now belongs to the session.
	delta, end := process.Poll()
	if delta != "ready\n" || end != nil {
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
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell fixture")
	}
	w := testWorkspace(t)
	defer w.TerminateShellJobs()
	_, err := monitorAction(t, w, "printf 'broken\\n' >&2; exit 42").StartMonitor(context.Background())
	if err == nil || !strings.Contains(err.Error(), "it exited with code 42. Its output:\nbroken") || w.RunningShellJobs() {
		t.Fatal(err)
	}
	a := monitorAction(t, w, "exec sleep 30")
	ctx, cancel := context.WithCancel(context.Background())
	timer := time.AfterFunc(100*time.Millisecond, cancel)
	defer timer.Stop()
	defer cancel()
	if _, err := a.StartMonitor(ctx); !errors.Is(err, context.Canceled) || w.RunningShellJobs() {
		t.Fatal(err)
	}
}

func TestMonitorExplicitStop(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell fixture")
	}
	w := testWorkspace(t)
	defer w.TerminateShellJobs()
	ctx := context.Background()
	m, err := monitorAction(t, w, "exec sleep 30").StartMonitor(ctx)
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
