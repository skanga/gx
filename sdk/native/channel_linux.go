//go:build gxnode && linux && cgo

package main

import "golang.org/x/sys/unix"

func openCoreChannel() ([2]int, error) {
	var pair [2]int
	err := unix.Pipe2(pair[:], unix.O_CLOEXEC|unix.O_NONBLOCK)
	return pair, err
}
