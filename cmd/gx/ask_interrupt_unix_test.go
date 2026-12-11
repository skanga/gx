//go:build unix

package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/creack/pty"
	"gx/internal/session"
)

func TestAskSIGINT(t *testing.T) {
	for _, tc := range []struct{ protocol, mode string }{{"chat", "--json"}, {"chat", "--stream-events"}, {"gateway", "--json"}} {
		mode := tc.mode
		t.Run(tc.protocol+mode, func(t *testing.T) {
			repo, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			if err := os.Mkdir(filepath.Join(repo, ".git"), 0700); err != nil {
				t.Fatal(err)
			}
			home := t.TempDir()
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			command := func(args ...string) *exec.Cmd {
				cmd := exec.CommandContext(ctx, os.Args[0], append([]string{"-test.run=^TestAskProcess$", "--", "ask"}, args...)...)
				cmd.Dir = repo
				cmd.Env = append(os.Environ(), "GX_ASK_CHILD=1", "GX_HOME="+home, "GX_PROVIDER="+tc.protocol, "GX_MODEL=fixture", "GX_BASE_URL=http://fixture/v1", "GX_API_KEY=fixture")
				if tc.protocol == "gateway" {
					cmd.Env = append(cmd.Env, "GX_GATEWAY_TURN_FIXTURE=1", "GX_GATEWAY_BASE_URL=http://localhost:8196", "AI_GATEWAY_API_KEY=own-key", "VERCEL_OIDC_TOKEN=")
				}
				return cmd
			}
			marker := filepath.Join(home, "held")
			cmd := command(mode, "inspect file")
			cmd.Env = append(cmd.Env, "GX_TEST_HELD_REQUEST="+marker)
			var stdout, stderr bytes.Buffer
			cmd.Stdout, cmd.Stderr = &stdout, &stderr
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 1)
			go func() { done <- cmd.Wait() }()
			for {
				if _, err := os.Stat(marker); err == nil {
					break
				}
				select {
				case err := <-done:
					t.Fatalf("ask exited before the request: %v %s", err, stderr.String())
				case <-time.After(10 * time.Millisecond):
				}
			}
			if err := cmd.Process.Signal(os.Interrupt); err != nil {
				t.Fatal(err)
			}
			err = <-done
			var exit *exec.ExitError
			if !errors.As(err, &exit) || exit.Sys().(syscall.WaitStatus).Signal() != syscall.SIGINT || stderr.Len() != 0 {
				t.Fatalf("termination: %v; stderr %q", err, stderr.String())
			}
			if mode == "--stream-events" {
				var event struct{ Type string }
				if err := json.Unmarshal(stdout.Bytes(), &event); err != nil || event.Type != "turn_start" {
					t.Fatal(stdout.String(), err)
				}
			} else if stdout.Len() != 0 {
				t.Fatal(stdout.String())
			}
			latest, err := session.LatestSummary(home, repo)
			if err != nil {
				t.Fatal(err)
			}
			detail, err := session.Inspect(home, repo, latest.ID, 0)
			if err != nil || len(detail.History) != 1 || detail.History[0].Kind != "interrupted" {
				t.Fatal(detail, err)
			}
			resume := command("--resume", latest.ID, "--json", "continue")
			resume.Env = append(resume.Env, "GX_TEST_FINAL_REPLY=Resumed.")
			raw, err := resume.CombinedOutput()
			var reply askResult
			if err != nil || json.Unmarshal(raw, &reply) != nil || reply.Final != "Resumed." || reply.Session != latest.ID {
				t.Fatal(string(raw), err)
			}
		})
	}
}

func TestAskUnreadableStdin(t *testing.T) {
	repo := t.TempDir()
	dir, err := os.Open(repo)
	if err != nil {
		t.Fatal(err)
	}
	defer dir.Close()
	cmd := exec.Command(os.Args[0], "-test.run=^TestAskProcess$", "--", "ask", "--json")
	cmd.Dir, cmd.Stdin = repo, dir
	cmd.Env = append(os.Environ(), "GX_ASK_CHILD=1", "GX_HOME="+filepath.Join(repo, "state"), "GX_PROVIDER=chat", "GX_MODEL=fixture")
	raw, err := cmd.CombinedOutput()
	var result askResult
	if err == nil || cmd.ProcessState.ExitCode() != 1 || json.Unmarshal(raw, &result) != nil || result.Error != "PromptInputReadFailed" {
		t.Fatal(err, string(raw))
	}
}

func TestAskDetachedTerminalHangup(t *testing.T) {
	for _, pending := range []bool{false, true} {
		name := "before prompt"
		if pending {
			name = "during approval"
		}
		t.Run(name, func(t *testing.T) {
			master, slave, err := pty.Open()
			if errors.Is(err, pty.ErrUnsupported) {
				t.Skip("pseudoterminals unavailable")
			}
			if err != nil {
				t.Fatal(err)
			}
			defer master.Close()
			defer slave.Close()
			repo := t.TempDir()
			if err := os.WriteFile(filepath.Join(repo, "sample.txt"), []byte("from fixture"), 0600); err != nil {
				t.Fatal(err)
			}
			args := []string{"-test.run=^TestAskProcess$", "--", "ask", "--json", "--ask", "--prompt-permissions"}
			if pending {
				args = append(args, "inspect file")
			} else if err := master.Close(); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, os.Args[0], args...)
			cmd.Dir = repo
			cmd.Stdin = slave
			cmd.Env = append(os.Environ(), "GX_ASK_CHILD=1", "GX_HOME="+t.TempDir(), "GX_PROVIDER=chat", "GX_MODEL=fixture", "GX_BASE_URL=http://fixture", "GX_API_KEY=fixture")
			var out bytes.Buffer
			cmd.Stdout = &out
			stderr, err := cmd.StderrPipe()
			if err != nil {
				t.Fatal(err)
			}
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			reader := bufio.NewReader(stderr)
			if pending {
				var prompt bytes.Buffer
				for !bytes.HasSuffix(prompt.Bytes(), []byte("Allow? [y/N] ")) {
					b, err := reader.ReadByte()
					if err != nil {
						cmd.Wait()
						t.Fatalf("approval prompt: %s %s (%v)", out.Bytes(), prompt.Bytes(), err)
					}
					prompt.WriteByte(b)
				}
				if err := master.Close(); err != nil {
					t.Fatal(err)
				}
			}
			remaining, err := io.ReadAll(reader)
			if err != nil {
				t.Fatal(err)
			}
			err = cmd.Wait()
			if err == nil || cmd.ProcessState.ExitCode() != 129 || out.Len() != 0 || len(remaining) != 0 {
				t.Fatalf("exit %v, stdout %q, stderr %q", err, out.Bytes(), remaining)
			}
		})
	}
}
