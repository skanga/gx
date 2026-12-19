//go:build !linux && !darwin && !freebsd && !netbsd && !openbsd && !dragonfly && !windows

package workspace

import (
	"errors"
	"os/exec"
)

const supportsShellTTY = false
const supportsShellProfiles = false

func configureCaptureSession(*exec.Cmd) {}
func endCaptureSession(cmd *exec.Cmd)   { cmd.Process.Kill() }

func runShellTTY(*exec.Cmd, *shellJob) error {
	return errors.New("interactive shell terminals are unavailable on this platform")
}
