//go:build gxnode && darwin && cgo

package main

import (
	"syscall"

	"golang.org/x/sys/unix"
)

func openCoreChannel() ([2]int, error) {
	// Darwin has no pipe2. As in os.Pipe, hold the fork lock until Go
	// children can no longer inherit the anonymous pipe descriptors.
	syscall.ForkLock.RLock()
	var pair [2]int
	err := unix.Pipe(pair[:])
	if err == nil {
		unix.CloseOnExec(pair[0])
		unix.CloseOnExec(pair[1])
	}
	syscall.ForkLock.RUnlock()
	if err != nil {
		return [2]int{}, err
	}
	for _, fd := range pair {
		if err := unix.SetNonblock(fd, true); err != nil {
			unix.Close(pair[0])
			unix.Close(pair[1])
			return [2]int{}, err
		}
	}
	return pair, nil
}
