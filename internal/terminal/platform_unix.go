//go:build !windows

package terminal

import (
	"io"
	"os"
	"syscall"
)

var watchedSignals = []os.Signal{os.Interrupt, syscall.SIGTERM, syscall.SIGHUP, syscall.SIGWINCH}

func resized(s os.Signal) bool { return s == syscall.SIGWINCH }

func readNativeConsole(io.Reader, func(inputEvent) bool) bool { return false }
