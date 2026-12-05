package workspace

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"gx/internal/model"
)

func TestCapturedShellSession(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX fixture command")
	}
	w := testWorkspace(t)
	defer w.CloseShellJobs()
	type result struct {
		State     string
		SessionID string `json:"session_id"`
		Delta     string `json:"output_delta"`
	}
	call := func(args map[string]any) result {
		t.Helper()
		raw, _ := json.Marshal(args)
		a, err := w.Prepare(context.Background(), model.Call{Name: "shell", Arguments: string(raw)})
		if err != nil {
			t.Fatal(err)
		}
		out, err := a.Execute(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		var r result
		if err = json.Unmarshal([]byte(out), &r); err != nil {
			t.Fatal(err, out)
		}
		return r
	}
	start := call(map[string]any{"command": "trap 'touch graceful; exit 0' TERM; printf started; touch ready; sleep 30; touch complete", "yield_time_ms": 0})
	if start.State != "running" || start.SessionID == "" {
		t.Fatal(start)
	}
	deadline := time.Now().Add(time.Second * 5)
	for {
		if _, err := os.Stat(filepath.Join(w.Root, "ready")); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("child did not start")
		}
		time.Sleep(5 * time.Millisecond)
	}
	output := start.Delta
	for output != "started" && time.Now().Before(deadline) {
		next := call(map[string]any{"action": "interact", "session_id": start.SessionID, "yield_time_ms": 10})
		if next.State != "running" {
			t.Fatal(next)
		}
		output += next.Delta
	}
	if output != "started" {
		t.Fatal(output)
	}
	stop := call(map[string]any{"action": "stop", "session_id": start.SessionID})
	if stop.State != "stopped" {
		t.Fatal(stop)
	}
	if _, err := os.Stat(filepath.Join(w.Root, "complete")); !os.IsNotExist(err) {
		t.Fatalf("command continued: %v", err)
	}
	if _, err := os.Stat(filepath.Join(w.Root, "graceful")); err != nil {
		t.Fatal("TERM handler did not run", err)
	}
	forced := call(map[string]any{"command": "trap '' TERM; sleep 30", "yield_time_ms": 0})
	killed := call(map[string]any{"session_id": forced.SessionID, "force": true})
	if killed.State != "stopped" {
		t.Fatal(killed)
	}
	second := call(map[string]any{"command": "sleep 30", "yield_time_ms": 0})
	job := w.jobs.get(second.SessionID)
	w.CloseShellJobs()
	select {
	case <-job.done:
	default:
		t.Fatal("command survived workspace shutdown")
	}
}
