//go:build !js

package debugtrace

import "syscall"

const nonblockFlag = syscall.O_NONBLOCK
