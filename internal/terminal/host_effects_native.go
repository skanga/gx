//go:build !js

package terminal

import (
	"context"
	"os/exec"
	"runtime"
	"strings"
	"time"
)

func openExternalURL(ctx context.Context, destination string) bool {
	var name string
	switch runtime.GOOS {
	case "darwin":
		name = "open"
	case "linux":
		name = "xdg-open"
	default:
		return false
	}
	return exec.CommandContext(ctx, name, destination).Run() == nil
}

func writeClipboard(text string) bool {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		cmd = exec.CommandContext(ctx, "pbcopy")
	case "linux":
		cmd = exec.CommandContext(ctx, "xclip", "-selection", "clipboard")
	default:
		return false
	}
	input := strings.NewReader(text)
	cmd.Stdin = input
	cmd.WaitDelay = 250 * time.Millisecond
	// os/exec ignores a broken stdin pipe when the helper exits successfully.
	// strings.Reader.WriteTo advances only by the bytes the pipe accepted.
	return cmd.Run() == nil && input.Len() == 0
}
