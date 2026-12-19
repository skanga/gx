//go:build linux || darwin || freebsd || netbsd || openbsd || dragonfly

package workspace

import (
	"os"

	"golang.org/x/sys/unix"
)

func instructionFileMetadata(f *os.File, info os.FileInfo) (uint64, uint64, uint64, uint64) {
	var st unix.Stat_t
	if unix.Fstat(int(f.Fd()), &st) == nil {
		return uint64(st.Size), uint64(st.Mtim.Nano()), uint64(st.Ctim.Nano()), uint64(st.Ino)
	}
	return uint64(info.Size()), uint64(info.ModTime().UnixNano()), 0, 0
}
