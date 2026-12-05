package workspace

import (
	"gx/internal/subprocess"
	"os"
	"os/exec"
	"path/filepath"

	"syscall"
)

func lockDirectory() (string, error) {
	cache, err := os.UserCacheDir()
	if err != nil {
		return "", err
	}
	dir := filepath.Join(cache, "gx", "edit-locks")
	return dir, os.MkdirAll(dir, 0700)
}

func configureProcess(cmd *exec.Cmd) {
	subprocess.Configure(cmd)
	if len(cmd.Args) == 5 && cmd.Args[1] == "/d" && cmd.Args[2] == "/s" && cmd.Args[3] == "/c" {
		// cmd.exe parses the command tail itself. Windows argv quoting would escape embedded quotes as if this were a C program.
		cmd.SysProcAttr.CmdLine = syscall.EscapeArg(cmd.Path) + " /d /s /c " + `"` + cmd.Args[4] + `"`
	}
}
