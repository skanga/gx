package hooks

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"syscall"
	"time"

	"gx/internal/profile"
	"gx/internal/subprocess"
)

var errHookOutputLimit = errors.New("wrote more output than gx reads")

type hookOutput struct {
	cancel context.CancelCauseFunc
	buf    bytes.Buffer
	limit  int
}

func (b *hookOutput) Write(p []byte) (int, error) {
	n := len(p)
	kept := min(n, b.limit-b.buf.Len())
	_, err := b.buf.Write(p[:kept])
	if kept < n {
		b.cancel(errHookOutputLimit)
		return kept, errHookOutputLimit
	}
	return n, err
}

func run(ctx context.Context, h profile.Hook, root, sessionID string, payload []byte) (stdout, stderr string, err error) {
	bounded, cancel := context.WithTimeout(ctx, time.Duration(h.TimeoutMS)*time.Millisecond)
	defer cancel()
	runCtx, stop := context.WithCancelCause(bounded)
	defer stop(nil)
	var cmd *exec.Cmd
	switch {
	case len(h.Argv) > 0:
		cmd = exec.CommandContext(runCtx, h.Argv[0], h.Argv[1:]...)
	case runtime.GOOS == "windows":
		cmd = exec.CommandContext(runCtx, "cmd.exe", "/d", "/s", "/c", h.Command)
	default:
		cmd = exec.CommandContext(runCtx, "/bin/sh", "-c", h.Command)
	}
	cmd.Dir = root
	cmd.Env = append(os.Environ(), "AI_AGENT=gx", "GX_PROJECT_DIR="+root, "GX_HOOK_EVENT="+h.Event, "FX_PROJECT_DIR="+root, "FX_HOOK_EVENT="+h.Event, "CLAUDE_PROJECT_DIR="+root)
	if sessionID != "" {
		cmd.Env = append(cmd.Env, "GX_SESSION_ID="+sessionID, "FX_SESSION_ID="+sessionID)
	}
	// Drain inherited output pipes until EOF, even if the immediate process has
	// already exited. The hook timeout also bounds descendants holding a pipe.
	stdoutRead, stdoutWrite, err := os.Pipe()
	if err != nil {
		return "", "", err
	}
	defer stdoutRead.Close()
	defer stdoutWrite.Close()
	stderrRead, stderrWrite, err := os.Pipe()
	if err != nil {
		return "", "", err
	}
	defer stderrRead.Close()
	defer stderrWrite.Close()
	stdinRead, stdinWrite, err := os.Pipe()
	if err != nil {
		return "", "", err
	}
	defer stdinRead.Close()
	defer stdinWrite.Close()
	cmd.Stdin, cmd.Stdout, cmd.Stderr = stdinRead, stdoutWrite, stderrWrite
	subprocess.Configure(cmd)
	// Keep one cancellation path active until both output streams are drained.
	// os/exec's own watcher can otherwise finish as soon as the leader exits.
	killGroup := cmd.Cancel
	cmd.Cancel = nil
	if err := cmd.Start(); err != nil {
		switch {
		case errors.Is(err, os.ErrPermission):
			return "", "", fmt.Errorf("%s: AccessDenied", cmd.Args[0])
		case errors.Is(err, os.ErrNotExist), errors.Is(err, exec.ErrNotFound):
			return "", "", fmt.Errorf("%s: FileNotFound", cmd.Args[0])
		case errors.Is(err, syscall.ENOEXEC):
			return "", "", fmt.Errorf("%s: InvalidExe", cmd.Args[0])
		}
		return "", "", err
	}
	stdinRead.Close()
	stdoutWrite.Close()
	stderrWrite.Close()
	stopped := make(chan struct{})
	stopWatching := context.AfterFunc(runCtx, func() {
		defer close(stopped)
		_ = killGroup()
		stdoutRead.Close()
		stderrRead.Close()
		stdinWrite.Close()
	})
	out, diag := hookOutput{cancel: stop, limit: 1 << 20}, hookOutput{cancel: stop, limit: 64 << 10}
	stdinDone := make(chan struct{})
	go func() {
		defer close(stdinDone)
		_, _ = stdinWrite.Write(payload)
		stdinWrite.Close()
	}()
	stderrDone := make(chan struct{})
	go func() {
		defer close(stderrDone)
		_, _ = io.Copy(&diag, stderrRead)
	}()
	_, _ = io.Copy(&out, stdoutRead)
	<-stderrDone
	err = cmd.Wait()
	stdinWrite.Close()
	<-stdinDone

	if !stopWatching() {
		<-stopped
	}

	if cause := context.Cause(runCtx); cause != nil {
		err = cause
	}
	return out.buf.String(), strings.Trim(diag.buf.String(), " \t\r\n"), err
}
