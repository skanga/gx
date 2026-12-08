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

func TestMonitorToolLifecycle(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell fixture")
	}
	ctx := context.Background()
	w := testWorkspace(t)
	defer w.TerminateShellJobs()
	storage := t.TempDir()
	w.Monitors = NewMonitors(storage, "s")
	prepare := func(args map[string]string) *Action {
		t.Helper()
		raw, _ := json.Marshal(args)
		a, err := w.Prepare(ctx, model.Call{Name: "monitor", Arguments: string(raw)})
		if err != nil {
			t.Fatal(err)
		}
		return a
	}
	run := func(a *Action) string {
		t.Helper()
		out, err := a.Execute(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	list := prepare(map[string]string{"action": "list"})
	if text := run(list); text != "No monitors are running." {
		t.Fatal(text)
	}
	command := "printf ready; while [ ! -f finish ]; do sleep 0.05; done; exit 7"
	start := prepare(map[string]string{"action": "start", "command": command, "label": "  ci\t job "})
	if start.PermissionTool() != "shell" || start.ShellCommand() != command {
		t.Fatal("start lost its shell permission identity")
	}
	run(start)
	text := run(list)
	id, after, ok := strings.Cut(text, "\t")
	if !ok || after != "ci job\t"+command+"\n" {
		t.Fatal(text)
	}
	busy := errors.New("busy")
	refuse := func(string) error { return busy }
	if err := w.Monitors.Poll(time.Now(), monitor.EventGap, refuse); !errors.Is(err, busy) {
		t.Fatal(err)
	}
	if w.ShellJobsBlockRestart() {
		t.Fatal("watcher blocked restart")
	}
	if note := w.Monitors.Logs.RestartNote(); !strings.Contains(note, command) {
		t.Fatal(note)
	}
	if err := os.WriteFile(filepath.Join(w.Root, "finish"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for w.RunningShellJobs() && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
		if err := w.Monitors.Poll(time.Now(), monitor.EventGap, refuse); !errors.Is(err, busy) {
			t.Fatal(err)
		}
	}
	if w.RunningShellJobs() || run(list) != text {
		t.Fatal("lost pending exit")
	}
	var frame string
	if err := w.Monitors.Poll(time.Now(), monitor.EventGap, func(s string) error { frame = s; return nil }); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(frame, "ready") || !strings.Contains(frame, "exited with code 7") || !strings.Contains(frame, id) || run(list) != "No monitors are running." {
		t.Fatal(frame)
	}
	run(prepare(map[string]string{"action": "start", "command": "exec sleep 30"}))
	id, _, _ = strings.Cut(run(list), "\t")
	if got := run(prepare(map[string]string{"action": "stop", "id": id})); got != "Monitor "+id+" stopped." {
		t.Fatal(got)
	}
	if err := w.Monitors.Poll(time.Now(), monitor.EventGap, func(string) error { t.Fatal("explicit stop sent an end event"); return nil }); err != nil {
		t.Fatal(err)
	}
	if w.ChildWorkspace().Monitors != nil {
		t.Fatal("child inherited parent monitors")
	}
}

func TestMonitorDecodesFXArguments(t *testing.T) {
	w := testWorkspace(t)
	w.Monitors = NewMonitors(t.TempDir(), "test")
	for _, tc := range []struct{ args, problem string }{
		{`[]`, "must be an object"},
		{`null`, "must be an object"},
		{`{`, "must be valid JSON"},
		{`{}`, `requires string field "action"`},
		{`{"action":null}`, `field "action" must be a string`},
		{`{"action":"list","command":false}`, `field "command" must be a string`},
		{`{"action":"list","pad":[1,2],"label":null,"command":null,"id":null}`, ""},
		{`{"action":"start","command":"x","label":"` + strings.Repeat("a", 64<<10) + `","pad":[1,2]}`, ""},
	} {
		action, err := w.Prepare(context.Background(), model.Call{Name: "monitor", Arguments: tc.args})
		if tc.problem != "" {
			if err == nil || !strings.Contains(err.Error(), tc.problem) {
				t.Errorf("expected %q, got %v", tc.problem, err)
			}
		} else if err != nil {
			t.Error(err)
		} else if action.monitor.action == "start" && (len(action.monitor.label) > 48 || !strings.HasSuffix(action.monitor.label, "...")) {
			t.Error("prepared monitor retained an unbounded label")
		}
	}
}
