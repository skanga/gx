package agent

import (
	"context"
	"runtime"
	"strings"
	"testing"

	"gx/internal/model"
	"gx/internal/session"
	"gx/internal/workspace"
)

func TestResumeShellHandles(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX command")
	}
	a, root := newTestAgent(t, "full-access")
	defer a.Workspace.TerminateShellJobs()
	const marker = "earlier shell session_id handles no longer exist"
	calls, want := 0, 0
	a.Provider = turnFunc(func(_ context.Context, h []model.Message, _ []model.Tool, _ func(string)) (model.Message, error) {
		calls++
		if calls == 1 {
			return model.Message{Role: "assistant", Calls: []model.Call{{ID: "watch", Name: "shell", Arguments: `{"command":"sleep 60","yield_time_ms":5}`}}}, nil
		}
		if calls == 2 && !strings.Contains(h[len(h)-1].Content, "shell-") {
			t.Fatal(h[len(h)-1].Content)
		}
		count := 0
		for _, m := range h {
			if strings.Contains(m.Content, marker) {
				count++
				if !m.RuntimeNote {
					t.Fatal("warning changed instructions")
				}
			}
		}
		if count != want {
			t.Fatalf("request %d got %d notices, want %d", calls, count, want)
		}
		return model.Message{Role: "assistant", Content: "done"}, nil
	})
	run := func(prompt string) {
		t.Helper()
		if err := a.Run(context.Background(), prompt); err != nil {
			t.Fatal(err)
		}
	}
	reopen := func() {
		id := a.Session.ID()
		if err := a.Session.Close(); err != nil {
			t.Fatal(err)
		}
		var err error
		a.Session, err = session.OpenID(root, a.Workspace.Root, id)
		if err != nil {
			t.Fatal(err)
		}
	}
	run("start watcher")
	reopen()
	run("still live")
	a.Workspace.TerminateShellJobs()
	fresh, err := workspace.Open(a.Workspace.Root, root+"/auth.json")
	if err != nil {
		t.Fatal(err)
	}
	a.Workspace = fresh
	reopen()
	want = 1
	run("after restart")
	run("and now?")
	if calls != 5 {
		t.Fatal(calls)
	}
}
