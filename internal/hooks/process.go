package hooks

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"time"

	"gx/internal/profile"
	"gx/internal/subprocess"
)

type hookOutput struct {
	buf   bytes.Buffer
	limit int
}

func (b *hookOutput) Write(p []byte) (int, error) {
	n := len(p)
	_, err := b.buf.Write(p[:min(n, max(0, b.limit-b.buf.Len()))])
	return n, err
}

func run(ctx context.Context, h profile.Hook, root, sessionID string, payload []byte) (stdout, stderr string, err error) {
	bounded, cancel := context.WithTimeout(ctx, time.Duration(h.TimeoutMS)*time.Millisecond)
	defer cancel()
	var cmd *exec.Cmd
	switch {
	case len(h.Argv) > 0:
		cmd = exec.CommandContext(bounded, h.Argv[0], h.Argv[1:]...)
	case runtime.GOOS == "windows":
		cmd = exec.CommandContext(bounded, "cmd.exe", "/d", "/s", "/c", h.Command)
	default:
		cmd = exec.CommandContext(bounded, "/bin/sh", "-c", h.Command)
	}
	cmd.Dir = root
	cmd.Env = append(os.Environ(), "AI_AGENT=gx", "GX_PROJECT_DIR="+root, "GX_HOOK_EVENT="+h.Event, "FX_PROJECT_DIR="+root, "FX_HOOK_EVENT="+h.Event, "CLAUDE_PROJECT_DIR="+root)
	if sessionID != "" {
		cmd.Env = append(cmd.Env, "GX_SESSION_ID="+sessionID, "FX_SESSION_ID="+sessionID)
	}
	cmd.Stdin = bytes.NewReader(payload)
	out, diag := hookOutput{limit: 1 << 20}, hookOutput{limit: 64 << 10}
	cmd.Stdout, cmd.Stderr = &out, &diag
	subprocess.Configure(cmd)
	cmd.WaitDelay = time.Second
	err = cmd.Run()
	if bounded.Err() != nil {
		err = bounded.Err()
	}
	return out.buf.String(), strings.TrimSpace(diag.buf.String()), err
}
