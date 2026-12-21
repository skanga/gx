//go:build unix

package workspace

import (
	"runtime"
	"strings"

	"golang.org/x/sys/unix"
)

// A metadata path can change to a FIFO between Lstat and Open.
const gitMetadataFlags = unix.O_NONBLOCK | unix.O_NOFOLLOW

func hostOperatingSystem() string {
	var uts unix.Utsname
	if unix.Uname(&uts) != nil {
		return runtime.GOOS
	}
	return strings.TrimSpace(unix.ByteSliceToString(uts.Sysname[:]) + " " + unix.ByteSliceToString(uts.Release[:]))
}
