package workspace

import (
	"os"
	"os/exec"
	"syscall"

	"golang.org/x/sys/windows"
	"gx/internal/subprocess"
)

func configureProcess(cmd *exec.Cmd) {
	subprocess.Configure(cmd)
	if len(cmd.Args) == 5 && cmd.Args[1] == "/d" && cmd.Args[2] == "/s" && cmd.Args[3] == "/c" {
		// cmd.exe parses the command tail itself. Windows argv quoting would escape embedded quotes as if this were a C program.
		cmd.SysProcAttr.CmdLine = syscall.EscapeArg(cmd.Path) + " /d /s /c " + `"` + cmd.Args[4] + `"`
	}
}

// configureProcess starts the child as a console process group. CTRL_BREAK
// lets the sandbox helper cancel its remote command within the grace period.
func terminateShell(p *os.Process) error {
	if p == nil || p.Pid <= 0 {
		return os.ErrProcessDone
	}
	return windows.GenerateConsoleCtrlEvent(windows.CTRL_BREAK_EVENT, uint32(p.Pid))
}
