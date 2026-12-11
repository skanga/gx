package acp

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"gx/internal/agent"
	"gx/internal/model"
	"gx/internal/session"
	"gx/internal/workspace"
)

func TestEditorShellShutdown(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fixture uses a POSIX shell trap")
	}
	for _, reason := range []string{"other", "exit"} {
		t.Run(reason, func(t *testing.T) {
			root := t.TempDir()
			w, err := workspace.Open(root, "")
			if err != nil {
				t.Fatal(err)
			}
			defer w.TerminateShellJobs()
			ss, err := session.Open(t.TempDir(), root, false)
			if err != nil {
				t.Fatal(err)
			}
			defer ss.Close()
			s := server{active: &active{a: &agent.Agent{Session: ss, Workspace: w}}}
			ctx := context.Background()
			// Keep the shell itself waiting for TERM once ready is visible.
			// An external sleep can start after the group has already received TERM.
			run, err := w.Prepare(ctx, model.Call{Name: "shell", Arguments: `{"command":"trap ': > stopped; exit 0' TERM; : > ready; while :; do :; done","yield_time_ms":0}`})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := run.Execute(ctx); err != nil {
				t.Fatal(err)
			}
			deadline := time.Now().Add(5 * time.Second)
			for {
				if _, err := os.Stat(filepath.Join(root, "ready")); err == nil {
					break
				}
				if time.Now().After(deadline) {
					t.Fatal("command did not start")
				}
				time.Sleep(10 * time.Millisecond)
			}
			if err := s.endSession(reason, nil); err != nil {
				t.Fatal(err)
			}
			_, err = os.Stat(filepath.Join(root, "stopped"))
			if reason == "other" && err != nil || reason == "exit" && !os.IsNotExist(err) {
				t.Fatalf("TERM marker after %s: %v", reason, err)
			}
			if _, err := run.Execute(ctx); err == nil || !strings.Contains(err.Error(), "closing") {
				t.Fatalf("launch after shutdown: %v", err)
			}
		})
	}
}
