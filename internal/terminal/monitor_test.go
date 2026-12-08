package terminal

import (
	"context"
	"encoding/json"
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
		reply.Calls = []model.Call{{Name: "monitor", ID: "watch", Arguments: `{"action":"start","command":"while [ ! -f release ]; do sleep 0.05; done; echo watch-finished; i=0; while [ $i -lt 22 ]; do echo more; i=$((i+1)); done; echo last-log-line","label":"ci"}`}}
	case m.Role == "tool" && m.ToolCallID == "watch":
		p.received <- m.Content
	case m.ChildMail && strings.HasPrefix(m.Content, monitor.Header):
		p.received <- m.Content
		if strings.Contains(m.Content, "exited with code 0") {
			var frame struct {
				OutputFile string `json:"output_file"`
			}
			if err := json.Unmarshal([]byte(strings.TrimPrefix(m.Content, monitor.Header)), &frame); err != nil {
				return model.Message{}, err
			}
			raw, _ := json.Marshal(map[string]string{"path": frame.OutputFile})
			reply.Content = ""
			reply.Calls = []model.Call{{Name: "read_file", ID: "watch-log", Arguments: string(raw)}}
		}
	case m.Role == "tool" && m.ToolCallID == "watch-log":
		p.received <- m.Content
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
	s, err := session.Open(root, repo, false)
	if err != nil {
		t.Fatal(err)
	}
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
			if _, err := os.Stat(filepath.Join(root, "monitors", s.ID())); !os.IsNotExist(err) {
				t.Errorf("monitor log directory survived quit: %v", err)
			}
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
	if body := next(); !strings.Contains(body, "last-log-line") {
		t.Fatal(body)
	}
}

func TestTerminalResumesWithMonitorRestartNotice(t *testing.T) {
	root, repo := t.TempDir(), t.TempDir()
	if err := os.WriteFile(filepath.Join(root, profile.SettingsFile), []byte(`{"experimental":{"monitor":true}}`), 0600); err != nil {
		t.Fatal(err)
	}
	s, err := session.Open(root, repo, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Append(model.Message{Role: "user", Content: "earlier turn"}); err != nil {
		t.Fatal(err)
	}
	if err := s.Append(model.Message{Role: "assistant", Content: "watching"}); err != nil {
		t.Fatal(err)
	}
	id := s.ID()
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	command := "touch should-not-restart"
	if err := monitor.NewLogDirectory(root, id).Save([]monitor.Entry{{Label: "ci", Command: command}}); err != nil {
		t.Fatal(err)
	}
	s, err = session.Open(root, repo, true)
	if err != nil {
		t.Fatal(err)
	}
	w, err := workspace.Open(repo, filepath.Join(root, "auth.json"))
	if err != nil {
		t.Fatal(err)
	}
	p := monitorProvider{make(chan string, 2)}
	a := &agent.Agent{Session: s, Workspace: w, Provider: p, Mode: "full-access", Profile: root, HookSurface: "interactive", ChildProvider: func(agent.Provider, profile.AgentProfile) (agent.Provider, string) { return p, "" }}
	var screen strings.Builder
	term := Terminal{Agent: a, Storage: root, Repo: repo, Out: &screen}
	r, writer := io.Pipe()
	done := make(chan error, 1)
	go func() { done <- term.Run(r, true) }()
	defer func() {
		writer.Close()
		select {
		case err := <-done:
			if !strings.Contains(screen.String(), "monitors ended when gx restarted") {
				t.Error("restart notice missing from terminal")
			}
			if err != nil {
				t.Error(err)
			}
		case <-time.After(5 * time.Second):
			t.Error("terminal did not exit")
		}
	}()
	select {
	case frame := <-p.received:
		var event struct {
			Agent, Message string
			ChildID        string `json:"child_id"`
		}
		if json.Unmarshal([]byte(strings.TrimPrefix(frame, monitor.Header)), &event) != nil || event.Agent != "gx" || event.ChildID != "restart" || !strings.Contains(event.Message, command) {
			t.Fatal(frame)
		}
	case <-time.After(8 * time.Second):
		t.Fatal("restart notice missing")
	}
	if _, err := os.Stat(filepath.Join(repo, "should-not-restart")); !os.IsNotExist(err) {
		t.Fatalf("resumed command executed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "monitors", id+".json")); !os.IsNotExist(err) {
		t.Fatalf("already reported record still present: %v", err)
	}
}

// Port of fx's buildHintLine monitor counts, through the raw composer.
func TestComposerShowsMonitorCount(t *testing.T) {
	s := session.NewEphemeral(t.TempDir())
	if _, _, err := s.Rename("fix the build"); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		count int
		title bool
		want  string
	}{
		{1, false, "1 monitor"}, {3, true, "3 monitors · fix the build"}, {0, true, "fix the build"}, {0, false, ""},
	} {
		var out strings.Builder
		term := Terminal{Agent: &agent.Agent{Session: s}, raw: true, fd: ^uintptr(0), Out: &out, monitorCount: tc.count}
		if tc.title {
			term.statusItems = map[string]bool{"session": true}
		}
		term.draw("gx> ", &composer{})
		if got := term.statusSegments(80); got != tc.want || !strings.Contains(out.String(), tc.want) || tc.count == 0 && strings.Contains(out.String(), "monitor") {
			t.Fatalf("count %d: status %q, composer %q", tc.count, got, out.String())
		}
	}
}

func TestNewSessionReportsStoppedMonitor(t *testing.T) {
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
	s, err := session.Open(root, repo, false)
	if err != nil {
		t.Fatal(err)
	}
	p := monitorProvider{make(chan string, 2)}
	a := &agent.Agent{Session: s, Workspace: w, Provider: p, Mode: "full-access", Profile: root, HookSurface: "interactive", ChildProvider: func(agent.Provider, profile.AgentProfile) (agent.Provider, string) { return p, "" }}
	var screen strings.Builder
	term := Terminal{Agent: a, Storage: root, Repo: repo, Out: &screen, InitialPrompt: "start watcher"}
	r, writer := io.Pipe()
	defer writer.Close()
	done := make(chan error, 1)
	go func() { done <- term.Run(r, false) }()
	select {
	case msg := <-p.received:
		if !strings.Contains(msg, "started") {
			t.Fatal(msg)
		}
	case <-time.After(12 * time.Second):
		t.Fatal("watcher did not start")
	}
	if _, err := io.WriteString(writer, "/new\n/quit\n"); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("terminal did not exit")
	}
	if got := screen.String(); !strings.Contains(got, "monitors of the earlier conversation were stopped") || a.Session == s || w.RunningShellJobs() {
		t.Fatal(got)
	}
}
