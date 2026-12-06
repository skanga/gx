//go:build linux || aix || solaris

package terminal

import "golang.org/x/sys/unix"

const getPromptMode = unix.TCGETS
const setPromptMode = unix.TCSETS

func discardPromptInput(fd int) { _ = unix.IoctlSetInt(fd, unix.TCFLSH, unix.TCIFLUSH) }
