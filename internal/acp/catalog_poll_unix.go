//go:build linux || darwin || freebsd || openbsd || netbsd || dragonfly

package acp

import (
	"os"

	"golang.org/x/sys/unix"
)

func inputReady(input, wake *os.File) bool {
	fds := []unix.PollFd{{Fd: int32(input.Fd()), Events: unix.POLLIN}, {Fd: int32(wake.Fd()), Events: unix.POLLIN}}
	for {
		_, err := unix.Poll(fds, -1)
		if err == unix.EINTR {
			continue
		}
		return err == nil && fds[1].Revents == 0 && fds[0].Revents&(unix.POLLIN|unix.POLLHUP|unix.POLLERR) != 0
	}
}
