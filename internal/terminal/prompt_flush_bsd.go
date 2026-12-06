//go:build darwin || freebsd || openbsd || netbsd || dragonfly

package terminal

import "golang.org/x/sys/unix"

const getPromptMode = unix.TIOCGETA
const setPromptMode = unix.TIOCSETA

func discardPromptInput(fd int) { _ = unix.IoctlSetPointerInt(fd, unix.TIOCFLUSH, 1) } // FREAD
