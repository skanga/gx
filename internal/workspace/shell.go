package workspace

import (
	"bytes"
	"context"

	"errors"
	"fmt"

	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"
)

// Git may invoke repository-defined clean filters even for status. Read the
// effective option names using the same trusted binary and isolated environment.
// Repositories using includes, filters or configured hooks go through review.
func simpleGit(ctx context.Context, dir string) bool {
	cmd := exec.CommandContext(ctx, "/usr/bin/git", "--no-pager", "config", "--null", "--no-includes", "--name-only", "--list")
	cmd.Dir = dir
	cmd.Env = gitEnvironment()
	var out limitedOutput
	cmd.Stdout = &out
	if cmd.Run() != nil || out.truncated {
		return false
	}
	for _, key := range strings.Split(out.buf.String(), "\x00") {
		switch key {
		case "", "core.repositoryformatversion", "core.filemode", "core.bare", "core.logallrefupdates", "core.ignorecase", "core.precomposeunicode", "user.name", "user.email", "remote.origin.url", "remote.origin.fetch":
			continue
		}
		if strings.HasPrefix(key, "branch.") && (strings.HasSuffix(key, ".merge") || strings.HasSuffix(key, ".remote")) {
			continue
		}
		return false
	}
	return true
}
func gitEnvironment() []string {
	return []string{"PATH=/usr/bin:/bin", "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_TERMINAL_PROMPT=0", "LC_ALL=C"}
}

type limitedOutput struct {
	buf       bytes.Buffer
	truncated bool
}

func (o *limitedOutput) Write(p []byte) (int, error) {
	n := min(outputLimit-o.buf.Len(), len(p))
	o.buf.Write(p[:n])
	o.truncated = o.truncated || n < len(p)
	return len(p), nil
}

// CommandExecutable identifies the program used by the prepared shell action.
func (a *Action) CommandExecutable() string {
	if a.providerLaunch != nil {
		return a.providerLaunch.Argv[0]
	}
	if len(a.direct) > 0 {
		return a.direct[0]
	}
	if a.shell.ShellPath != "" {
		return a.shell.ShellPath
	}
	if runtime.GOOS == "windows" {
		return filepath.Join(os.Getenv("SystemRoot"), "System32", "cmd.exe")
	}
	return "/bin/sh"
}

func (a *Action) runTo(ctx context.Context, job *shellJob) (int, error) {
	if launch := a.providerLaunch; launch != nil {
		cmd := exec.CommandContext(ctx, launch.Argv[0], launch.Argv[1:]...)
		return a.runProcess(ctx, job, cmd)
	}
	var cmd *exec.Cmd
	epoch := a.shellEpoch
	if epoch != startupCache.revision("") {
		return -1, errors.New("shell startup files changed after approval; request the command again")
	}
	if a.shell.Reload && !a.shell.TTY {
		epoch = ReloadShellStartup()
	}
	if len(a.direct) > 0 {
		if a.direct[0] == "pwd" {
			_, err := fmt.Fprintln(job, a.Target)
			return 0, err
		}
		if a.direct[0] == "/usr/bin/git" && !simpleGit(ctx, a.Target) {
			return -1, errors.New("git configuration changed; request a new command")
		}
		cmd = exec.CommandContext(ctx, a.CommandExecutable(), a.direct[1:]...)
		if a.direct[0] != "/usr/bin/which" {
			cmd.Env = append(childEnvironment(), "PATH=/usr/local/bin:/usr/bin:/bin")
		}
		if a.direct[0] == "/usr/bin/git" {
			cmd.Env = gitEnvironment()
		}
	} else if a.shell.Profile != "" {
		if a.shell.Profile == "user" && !a.shell.TTY && !strings.ContainsRune(a.shell.Command, 0) {
			snapshot, err := startupCache.acquire(ctx, a.shell.ShellPath, a.Target, epoch)
			if err != nil {
				return -1, err
			}
			if snapshot.env != nil {
				code, restoreFailed, err := a.runSnapshot(ctx, job, snapshot)
				if !restoreFailed {
					return code, err
				}
				startupCache.replayFailed(snapshot)
				if epoch != startupCache.revision("") {
					return -1, errors.New("shell startup changed after approval; request the command again")
				}
			}
		}
		cmd = exec.CommandContext(ctx, a.CommandExecutable(), a.shell.profileArgs()...)
	} else if runtime.GOOS == "windows" {
		cmd = exec.CommandContext(ctx, a.CommandExecutable(), "/d", "/s", "/c", a.args["command"])
	} else {
		cmd = exec.CommandContext(ctx, a.CommandExecutable(), "-c", a.args["command"])
	}
	return a.runProcess(ctx, job, cmd)
}

func (a *Action) runSnapshot(ctx context.Context, job *shellJob, snapshot *shellSnapshot) (code int, restoreFailed bool, err error) {
	reader, writer, err := os.Pipe()
	if err != nil {
		return -1, false, err
	}
	defer reader.Close()
	cmd := snapshot.command(ctx, a.shell.Command, writer)
	code, err = a.runProcess(ctx, job, cmd)
	writer.Close()
	if err != nil || code != 125 {
		return code, false, err
	}
	// A startup script can leave a descendant holding an inherited descriptor.
	// Only a positive failure byte authorizes a second launch.
	if err := reader.SetReadDeadline(time.Now().Add(100 * time.Millisecond)); err != nil {
		return code, false, nil
	}
	var status [1]byte
	n, _ := reader.Read(status[:])
	return code, n == 1 && status[0] == 'F', nil
}

func (a *Action) runProcess(ctx context.Context, job *shellJob, cmd *exec.Cmd) (int, error) {
	if cmd.Env == nil {
		cmd.Env = childEnvironment()
	}
	// os/exec keeps the last value when the parent already set AI_AGENT.
	cmd.Env = append(cmd.Env, "AI_AGENT=gx")
	job.bridge.Attach(cmd)
	cmd.Dir = a.Target
	configureProcess(cmd)
	cmd.WaitDelay = time.Second
	var killTimer *time.Timer
	if job.stopGrace > 0 {
		killTree := cmd.Cancel
		cmd.Cancel = func() error {
			if ctx.Err() != context.DeadlineExceeded || terminateShell(cmd.Process) != nil {
				return killTree()
			}
			killTimer = time.AfterFunc(job.stopGrace, func() { _ = killTree() })
			return nil
		}
		cmd.WaitDelay = job.stopGrace + time.Second
		// Wait joins os/exec's cancellation watcher before returning.
		defer func() {
			if killTimer != nil {
				killTimer.Stop()
			}
		}()
	}
	var err error
	if a.shell.TTY {
		err = runShellTTY(cmd, job)
	} else {
		cmd.Stdout = job
		cmd.Stderr = shellStderr{job}
		job.mu.Lock()
		if job.stopped {
			job.mu.Unlock()
			return -1, context.Canceled
		}
		err = cmd.Start()
		if err == nil {
			if job.process == nil {
				close(job.started)
			}
			job.process = cmd.Process
		}
		job.mu.Unlock()
		if err == nil {
			err = cmd.Wait()
		}
	}
	if cmd.ProcessState != nil {
		if status, ok := cmd.ProcessState.Sys().(syscall.WaitStatus); ok && status.Signaled() {
			job.signal = int(status.Signal())
		}
	}
	if ctx.Err() != nil {
		if cmd.ProcessState != nil {
			return cmd.ProcessState.ExitCode(), ctx.Err()
		}
		return -1, ctx.Err()
	}
	code := 0
	if err != nil {
		var exit *exec.ExitError
		if !errors.As(err, &exit) {
			return -1, fmt.Errorf("shell: %w", err)
		}
		code = exit.ExitCode()
	}
	return code, nil
}
func childEnvironment() []string {
	env := os.Environ()
	kept := env[:0]
	for _, entry := range env {
		key, _, _ := strings.Cut(entry, "=")
		if runtime.GOOS == "windows" {
			key = strings.ToUpper(key)
		}
		if key != "GX_MCP_LOOKUP_V1" && key != "GX_API_KEY" && key != "OPENAI_API_KEY" {
			kept = append(kept, entry)
		}
	}
	return kept
}
