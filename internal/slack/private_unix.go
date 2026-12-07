//go:build unix

package slack

import (
	"os"
	"syscall"
)

func privateRecord(info os.FileInfo) bool {
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && info.Mode().IsRegular() && info.Mode().Perm() == 0600 && stat.Nlink == 1 && stat.Uid == uint32(os.Geteuid())
}

func privateDirectory(info os.FileInfo) bool {
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && info.IsDir() && info.Mode().Perm()&0077 == 0 && stat.Uid == uint32(os.Geteuid())
}
