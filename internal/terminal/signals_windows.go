package terminal

import (
	"os"
	"syscall"
)

var watchedSignals = []os.Signal{os.Interrupt, syscall.SIGTERM}

func stopForJobControl() error { return nil }

func resized(s os.Signal) bool { return false }

// The native console handles paste through line input.
func waitTerminalInput(*os.File) error { return nil }

func exitHangup() error { return ExitSignal(syscall.SIGHUP) }
