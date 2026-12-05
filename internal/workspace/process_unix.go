//go:build unix

package workspace

import (
	"os/exec"

	"gx/internal/subprocess"
)

func configureProcess(cmd *exec.Cmd) {
	subprocess.Configure(cmd)
}
