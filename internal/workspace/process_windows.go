package workspace

import (
	"errors"
	"os"
	"os/exec"
	"syscall"

	"gx/internal/subprocess"
)

func configureProcess(cmd *exec.Cmd) {
	subprocess.Configure(cmd)
	if len(cmd.Args) == 5 && cmd.Args[1] == "/d" && cmd.Args[2] == "/s" && cmd.Args[3] == "/c" {
		// cmd.exe parses the command tail itself. Windows argv quoting would escape embedded quotes as if this were a C program.
		cmd.SysProcAttr.CmdLine = syscall.EscapeArg(cmd.Path) + " /d /s /c " + `"` + cmd.Args[4] + `"`
	}
}

func terminateShell(*os.Process) error { return errors.New("use process-tree cancellation on Windows") }
