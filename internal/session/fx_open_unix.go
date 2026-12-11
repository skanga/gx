//go:build unix

package session

import "golang.org/x/sys/unix"

const fxResumeFlags = unix.O_RDWR | unix.O_NOFOLLOW | unix.O_NONBLOCK | unix.O_NOCTTY
