package terminal

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"gx/internal/agent"
	"gx/internal/model"
	"gx/internal/monitor"
	"gx/internal/profile"
	"gx/internal/session"
	"gx/internal/workspace"
)

type monitorProvider struct{ received chan string }

func (p monitorProvider) Turn(ctx context.Context, messages []model.Message, tools []model.Tool, print func(string)) (model.Message, error) {
	m := messages[len(messages)-1]
	reply := model.Message{Role: "assistant", Content: "waiting for watcher"}
	switch {
	case m.Role == "user" && m.Content == "start watcher":
		if !slices.ContainsFunc(tools, func(t model.Tool) bool { return t.Name == "monitor" }) {
			return model.Message{}, fmt.Errorf("monitor missing from catalog")
		}
		reply.Content = ""
		reply.Calls = []model.Call{{Name: "monitor", ID: "watch", Arguments: `{"action":"start","command":"while [ ! -f release ]; do sleep 0.05; done; echo watch-finished","label":"ci"}`}}
	case m.Role == "tool" && m.ToolCallID == "watch":
		p.received <- m.Content
	case m.ChildMail && strings.HasPrefix(m.Content, monitor.Header):
		p.received <- m.Content
		reply.Content = "received watcher output"
	}
	return reply, nil
}

func TestTerminalDeliversMonitorOutputAfterTurnEnds(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX watcher command")
	}
	root, repo := t.TempDir(), t.TempDir()
	if err := os.WriteFile(filepath.Join(root, profile.SettingsFile), []byte(`{"experimental":{"monitor":true}}`), 0600); err != nil {
		t.Fatal(err)
	}
	w, err := workspace.Open(repo, filepath.Join(root, "auth.json"))
	if err != nil {
		t.Fatal(err)
	}
	s := session.NewEphemeral(repo)
	p := monitorProvider{make(chan string, 5)}
	a := &agent.Agent{Session: s, Workspace: w, Provider: p, Mode: "full-access", Profile: root, HookSurface: "interactive", ChildProvider: func(agent.Provider, profile.AgentProfile) (agent.Provider, string) { return p, "" }}
	term := Terminal{Agent: a, Storage: root, Repo: repo, Out: io.Discard, InitialPrompt: "start watcher"}
	r, writer := io.Pipe()
	done := make(chan error, 1)
	go func() { done <- term.Run(r, false) }()
	defer func() {
		writer.Close()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Error("terminal did not exit")
		}
	}()
	next := func() string {
		t.Helper()
		select {
		case msg := <-p.received:
			return msg
		case err := <-done:
			done <- err
			t.Fatalf("terminal exited: %v", err)
		case <-time.After(12 * time.Second):
			t.Fatalf("provider did not receive expected message: %+v", s.Messages())
		}
		return ""
	}
	if msg := next(); !strings.Contains(msg, "started") {
		t.Fatal(msg)
	}
	until := time.Now().Add(5 * time.Second)
	for s.HasPendingTurn() && time.Now().Before(until) {
		time.Sleep(10 * time.Millisecond)
	}
	if s.HasPendingTurn() {
		t.Fatal("initial turn did not settle")
	}
	if err := os.WriteFile(filepath.Join(repo, "release"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	msg := next()
	if !strings.Contains(msg, "watch-finished") {
		t.Fatal(msg)
	}
	if !strings.Contains(msg, "exited with code 0") {
		if end := next(); !strings.Contains(end, "exited with code 0") {
			t.Fatal(end)
		}
	}
}
