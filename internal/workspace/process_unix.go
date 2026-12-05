//go:build unix

package workspace

import (
	"errors"
	"fmt"
	"gx/internal/subprocess"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
)

// Use one directory per uid, independent of the workspace, GX_HOME and
// caller-selected TMPDIR so that separate sessions agree on each target.
func lockDirectory() (string, error) {
	dir := filepath.Join("/tmp", fmt.Sprintf("gx-edit-locks-%d", os.Getuid()))
	if err := os.Mkdir(dir, 0700); err != nil && !errors.Is(err, os.ErrExist) {
		return "", err
	}
	info, err := os.Lstat(dir)
	if err != nil {
		return "", err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || !info.IsDir() || info.Mode().Perm()&0077 != 0 || stat.Uid != uint32(os.Getuid()) {
		return "", fmt.Errorf("unsafe ownership or permissions on edit lock directory %s", dir)
	}
	return dir, nil
}

func configureProcess(cmd *exec.Cmd) {
	subprocess.Configure(cmd)
}
