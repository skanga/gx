//go:build darwin || freebsd || netbsd

package profile

import (
	"os"
	"syscall"
)

func shortcutChangeTime(info os.FileInfo) int64 {
	return info.Sys().(*syscall.Stat_t).Ctimespec.Nano()
}
