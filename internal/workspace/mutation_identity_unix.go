//go:build !windows

package workspace

import (
	"os"
	"runtime"
	"syscall"
)

func mutationIdentity(_ string, info os.FileInfo) (mutationID, error) {
	stat := info.Sys().(*syscall.Stat_t)
	device := uint64(0)
	switch runtime.GOOS {
	case "linux", "android":
		device = uint64(stat.Dev)
	case "darwin", "ios":
		device = uint64(uint32(stat.Dev))
	}
	return mutationID{device, uint64(stat.Ino)}, nil
}

func visionFileInfo(path string) (os.FileInfo, error) { return os.Stat(path) }
