package workspace

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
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
	for _, action := range []string{"interact", "stop"} {
		again := call(map[string]any{"action": action, "session_id": start.SessionID})
		if again.State != "stopped" || again.SessionID != start.SessionID || again.Delta != "" {
			t.Fatal(again)
		}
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

func TestInteractiveShellInput(t *testing.T) {
	if !supportsShellProfiles {
		t.Skip("requires a local PTY")
	}
	w := testWorkspace(t)
	defer w.CloseShellJobs()
	ctx := context.Background()
	prepare := func(args map[string]any) *Action {
		t.Helper()
		raw, _ := json.Marshal(args)
		a, err := w.Prepare(ctx, model.Call{Name: "shell", Arguments: string(raw)})
		if err != nil {
			t.Fatal(err)
		}
		return a
	}
	var started struct {
		SessionID string `json:"session_id"`
		Backend   string
		Output    string
	}
	a := prepare(map[string]any{"command": "test -t 0 && test -t 1 && test -t 2 && printf 'Name? ' && read -r name && printf 'Hello, %s' \"$name\"", "tty": true, "profile": "clean", "yield_time_ms": 0})
	out, err := a.Execute(ctx)
	if err != nil || json.Unmarshal([]byte(out), &started) != nil || started.SessionID == "" || started.Backend != "tty" {
		t.Fatal(out, err)
	}
	reply := prepare(map[string]any{"session_id": started.SessionID, "chars": "Renée\n", "yield_time_ms": 2000})
	if reply.Routine {
		t.Fatal("terminal input was classified as a read-only poll")
	}
	out, err = reply.Execute(ctx)
	var done struct {
		State, Output string
		Accepted      int  `json:"accepted_bytes"`
		ExitCode      *int `json:"exit_code"`
	}
	if err != nil || json.Unmarshal([]byte(out), &done) != nil || done.Accepted != len("Renée\n") || done.State != "completed" || done.ExitCode == nil || *done.ExitCode != 0 || !strings.Contains(started.Output+done.Output, "Hello, Renée") {
		t.Fatal(out, err)
	}
}

func TestTTYTimeoutResult(t *testing.T) {
	if !supportsShellProfiles {
		t.Skip("requires a local PTY")
	}
	w := testWorkspace(t)
	defer w.CloseShellJobs()
	ctx := context.Background()
	a, err := w.Prepare(ctx, model.Call{Name: "shell", Arguments: `{"command":"printf ready; exec sleep 30","tty":true,"profile":"clean","timeout_ms":250}`})
	if err != nil {
		t.Fatal(err)
	}
	out, err := a.Execute(ctx)
	var result struct {
		State, Error, Output string
		Signal               int
		ExitCode             *int  `json:"exit_code"`
		Duration             int64 `json:"duration_ms"`
	}
	if err != nil || json.Unmarshal([]byte(out), &result) != nil || result.State != "completed" || result.Error != "TimeoutExpired" || result.Signal == 0 || result.ExitCode != nil || result.Duration < 200 || result.Output != "ready" {
		t.Fatal(out, err)
	}
	meta := a.CommandResult
	if !a.CommandFailed || meta == nil || !meta.TimedOut || meta.Signal == nil || *meta.Signal != result.Signal ||
		meta.ExitCode != nil || meta.StdoutBytes != 5 || meta.StderrBytes != 0 || meta.DurationMS != result.Duration {
		t.Fatalf("timeout metadata = %+v", meta)
	}
}

// Ports fx's timeout test for a shell that starts its own foreground job group.
func TestNestedTTYDeadline(t *testing.T) {
	if !supportsShellProfiles {
		t.Skip("requires a local PTY")
	}
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("requires bash job control")
	}
	w := testWorkspace(t)
	defer w.CloseShellJobs()
	a, err := w.Prepare(context.Background(), model.Call{Name: "shell", Arguments: `{"command":"bash --norc --noprofile -i -c 'touch ready; sleep 1; touch finished'","tty":true,"profile":"clean","timeout_ms":250}`})
	if err != nil {
		t.Fatal(err)
	}
	out, err := a.Execute(context.Background())
	var result struct{ Error string }
	if err != nil || json.Unmarshal([]byte(out), &result) != nil || result.Error != "TimeoutExpired" {
		t.Fatal(out, err)
	}
	if _, err := os.Stat(filepath.Join(w.Root, "ready")); err != nil {
		t.Fatal(err)
	}
	time.Sleep(time.Second)
	if _, err := os.Stat(filepath.Join(w.Root, "finished")); !os.IsNotExist(err) {
		t.Fatalf("nested shell continued after its deadline: %v", err)
	}
}

func TestReviewReceiverKeepsTerminalMetadataAcrossOutputReads(t *testing.T) {
	j := &shellJob{id: "job", target: "target", launchCommand: "example", tty: true, done: make(chan struct{})}
	w := &Workspace{jobs: &shellJobs{entries: map[string]*shellJob{"job": j}}}
	a := &Action{workspace: w, shell: ShellRun{SessionID: "job"}}
	j.Write([]byte(strings.Repeat("a", 2048)))
	j.Write([]byte("prompt"))
	j.output = shellOutput{} // The model already polled the output delta.
	r, err := a.ReviewReceiver()
	if err != nil || r == nil || r.Cwd != "target" || r.LaunchCommand != "example" || r.SessionID != "job" || r.UntrustedOutputTail != strings.Repeat("a", 2042)+"prompt" {
		t.Fatal(r)
	}
	close(j.done)
	var ended *ShellInputEnded
	if r, err := a.ReviewReceiver(); r != nil || !errors.As(err, &ended) || ended.ID != "job" {
		t.Fatal("ended receiver")
	}
}
