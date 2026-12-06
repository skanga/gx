//go:build darwin || freebsd || openbsd || netbsd || dragonfly

package terminal

import "golang.org/x/sys/unix"

func discardPromptInput(fd int) { _ = unix.IoctlSetPointerInt(fd, unix.TIOCFLUSH, 1) } // FREAD
