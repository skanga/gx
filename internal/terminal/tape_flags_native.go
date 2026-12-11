//go:build !js

package terminal

import "syscall"

const tapeNonblock = syscall.O_NONBLOCK
