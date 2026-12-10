//go:build unix || js

package mcp

import (
	"os"
	"syscall"
)

func hasHardLinks(_ *os.File, info os.FileInfo) (bool, error) {
	return info.Sys().(*syscall.Stat_t).Nlink > 1, nil
}
