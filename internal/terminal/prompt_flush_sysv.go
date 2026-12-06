//go:build linux || aix || solaris

package terminal

import "golang.org/x/sys/unix"

func discardPromptInput(fd int) { _ = unix.IoctlSetInt(fd, unix.TCFLSH, unix.TCIFLUSH) }
