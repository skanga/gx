package workspace

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"syscall"
)

func configureProcess(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: syscall.CREATE_NEW_PROCESS_GROUP}
	if len(cmd.Args) == 5 && cmd.Args[1] == "/d" && cmd.Args[2] == "/s" && cmd.Args[3] == "/c" {
		// cmd.exe parses the command tail itself. Windows argv quoting would escape embedded quotes as if this were a C program.
		cmd.SysProcAttr.CmdLine = syscall.EscapeArg(cmd.Path) + " /d /s /c " + `"` + cmd.Args[4] + `"`
	}
	cmd.Cancel = func() error {
		// /T includes subprocesses started by cmd.exe.
		kill := exec.Command(filepath.Join(os.Getenv("SystemRoot"), "System32", "taskkill.exe"), "/F", "/T", "/PID", strconv.Itoa(cmd.Process.Pid))
		if err := kill.Run(); err != nil {
			return cmd.Process.Kill()
		}
		return nil
	}
}

func lockDirectory() (string, error) {
	cache, err := os.UserCacheDir()
	if err != nil {
		return "", err
	}
	dir := filepath.Join(cache, "gx", "edit-locks")
	return dir, os.MkdirAll(dir, 0700)
}
