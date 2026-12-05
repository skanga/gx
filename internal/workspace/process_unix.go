//go:build unix

package workspace

import (
	"os"
	"os/exec"
	"syscall"

	"gx/internal/subprocess"
)

func configureProcess(cmd *exec.Cmd) {
	subprocess.Configure(cmd)
}

func terminateShell(p *os.Process) error { return syscall.Kill(-p.Pid, syscall.SIGTERM) }
