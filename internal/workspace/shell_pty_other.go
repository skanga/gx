//go:build !linux && !darwin && !freebsd && !netbsd && !openbsd && !dragonfly

package workspace

import (
	"errors"
	"os/exec"
)

const supportsShellTTY = false

func runShellTTY(*exec.Cmd, *shellJob) error {
	return errors.New("interactive shell terminals are unavailable on this platform")
}
