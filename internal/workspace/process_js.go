package workspace

import (
	"os"
	"os/exec"

	"gx/internal/subprocess"
)

func configureProcess(cmd *exec.Cmd)     { subprocess.Configure(cmd) }
func terminateShell(p *os.Process) error { return p.Kill() }
