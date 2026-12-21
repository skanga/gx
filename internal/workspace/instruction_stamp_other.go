//go:build !linux && !darwin && !freebsd && !netbsd && !openbsd && !dragonfly && !windows

package workspace

import "os"

func instructionFileMetadata(f *os.File, info os.FileInfo) (uint64, uint64, uint64, uint64) {
	return uint64(info.Size()), uint64(info.ModTime().UnixNano()), 0, 0
}
