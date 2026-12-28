//go:build unix

package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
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

func TestAskOutputDisconnectDuringReply(t *testing.T) {
	t.Run("terminal", func(t *testing.T) { testAskOutputDisconnect(t, pty.Open, 129) })
	t.Run("pipe", func(t *testing.T) { testAskOutputDisconnect(t, os.Pipe, 141) })
}

func testAskOutputDisconnect(t *testing.T, open func() (*os.File, *os.File, error), wantExit int) {
	outputReader, outputWriter, err := open()
	if errors.Is(err, pty.ErrUnsupported) {
		t.Skip("pseudoterminals unavailable")
	}
	if err != nil {
		t.Fatal(err)
	}
	defer outputReader.Close()
	defer outputWriter.Close()
	response, send, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer response.Close()
	defer send.Close()
	repo, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()
	command := func(args ...string) *exec.Cmd {
		cmd := exec.CommandContext(ctx, os.Args[0], append([]string{"-test.run=^TestAskProcess$", "--", "ask"}, args...)...)
		cmd.Dir = repo
		cmd.Env = append(os.Environ(), "GX_ASK_CHILD=1", "GX_HOME="+home, "GX_PROVIDER=chat", "GX_MODEL=fixture", "GX_BASE_URL=http://fixture", "GX_API_KEY=fixture", "TERM=dumb")
		return cmd
	}
	cmd := command("inspect file")
	cmd.Env = append(cmd.Env, "GX_TEST_STREAM_FD=3")
	cmd.ExtraFiles = []*os.File{response}
	cmd.Stdout = outputWriter
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	outputWriter.Close()
	response.Close()
	sendDelta := func(text string) {
		if _, err := fmt.Fprintf(send, "data: {\"choices\":[{\"delta\":{\"content\":%q}}]}\n\n", text); err != nil {
			t.Fatal(err)
		}
	}
	sendDelta("Visible before disconnect.\n\n")
	reader := bufio.NewReader(outputReader)
	for {
		line, err := reader.ReadString('\n')
		if err != nil {
			cmd.Wait()
			t.Fatalf("terminal: %v; stderr %q", err, stderr.String())
		}
		if strings.Contains(line, "Visible before disconnect.") {
			break
		}
	}
	outputReader.Close()
	sendDelta("After disconnect.\n\n")
	send.Close()
	err = cmd.Wait()
	if err == nil || cmd.ProcessState.ExitCode() != wantExit || stderr.Len() != 0 {
		t.Fatalf("exit %v, stderr %q", err, stderr.Bytes())
	}
	latest, err := session.LatestSummary(home, repo)
	if err != nil {
		t.Fatal(err)
	}
	detail, err := session.Inspect(home, repo, latest.ID, 0)
	if err != nil || len(detail.History) != 1 {
		t.Fatalf("saved history: %+v (%v)", detail, err)
	}
	turn := detail.History[0]
	if turn.Kind != "interrupted" || turn.User.Text != "inspect file" || turn.Assistant == nil || !strings.Contains(*turn.Assistant, "Visible before disconnect.") {
		t.Fatalf("lost partial response: %+v", turn)
	}
	resume := command("--resume", latest.ID, "--json", "continue")
	resume.Env = append(resume.Env, "GX_TEST_FINAL_REPLY=Resumed.")
	out, err := resume.CombinedOutput()
	var result askResult
	if err != nil || json.Unmarshal(out, &result) != nil || result.Session != latest.ID || result.Final != "Resumed." {
		t.Fatalf("resume: %s (%v)", out, err)
	}
}

func TestUnwritableStdout(t *testing.T) {
	// An open read-only descriptor forces write to fail even when the Go
	// runtime would otherwise replace a closed standard descriptor with /dev/null.
	sink, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	defer sink.Close()
	cases := [][]string{
		{"--version"}, {"status"}, {"sessions", "--json"},
		{"hook", "list"}, {"hook", "list", "--json"}, {"mcp", "list"},
		{"ask", "hello"}, {"ask", "--json", "hello"},
	}
	for _, command := range strings.Fields("acp doctor hook login logout models permissions provider slack status upgrade usage workspace") {
		cases = append(cases, []string{command, "--help"})
	}
	for _, args := range cases {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			home := t.TempDir()
			trace := filepath.Join(home, "trace.log")
			cmd := exec.Command(os.Args[0], append([]string{"-test.run=^TestAskProcess$", "--"}, args...)...)
			cmd.Dir = t.TempDir()
			cmd.Env = append(os.Environ(), "GX_ASK_CHILD=1", "GX_HOME="+home, "GX_TRACE_LOG="+trace, "GX_TRACE_SCOPES=core", "GX_PROVIDER=chat", "GX_MODEL=fixture", "GX_BASE_URL=http://fixture", "GX_API_KEY=fixture", "GX_TEST_FINAL_REPLY=saved-output-fixture")
			var diag bytes.Buffer
			cmd.Stdout, cmd.Stderr = sink, &diag
			err := cmd.Run()
			if cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != 1 || diag.String() != "gx: couldn't write the output\n" {
				t.Fatalf("%v: %q", err, diag.String())
			}
			source := "command"
			if args[0] == "ask" {
				source = "ask"
				repo, err := filepath.EvalSymlinks(cmd.Dir)
				if err != nil {
					t.Fatal(err)
				}
				latest, err := session.LatestSummary(home, repo)
				if err != nil {
					t.Fatal(err)
				}
				detail, err := session.Inspect(home, repo, latest.ID, 0)
				if err != nil {
					t.Fatal(err)
				}
				history, err := json.Marshal(detail.History)
				if err != nil || !bytes.Contains(history, []byte(`"saved-output-fixture"`)) {
					t.Fatalf("missing saved answer: %s", history)
				}
			}
			log, err := os.ReadFile(trace)
			if err != nil || !bytes.Contains(log, []byte(source+" output write failed err=WriteFailed")) || !bytes.Contains(log, []byte("command error err=OutputWriteFailed")) {
				t.Fatalf("%v: %s", err, log)
			}
		})
	}
}
