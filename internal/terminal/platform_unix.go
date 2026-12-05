//go:build !windows

package terminal

import (
	"io"
	"os"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

var watchedSignals = []os.Signal{os.Interrupt, syscall.SIGTERM, syscall.SIGHUP, syscall.SIGWINCH}

func resized(s os.Signal) bool { return s == syscall.SIGWINCH }

func readNativeConsole(io.Reader, func(inputEvent) bool) bool { return false }

// Poll the descriptor before the next blocking read. An interrupted poll
// retains its deadline, and queued bytes take priority even after SIGCONT.
func waitTerminalInput(f *os.File) error {
	fd := []unix.PollFd{{Fd: int32(f.Fd()), Events: unix.POLLIN}}
	deadline := time.Now().Add(time.Second)
	for {
		remaining := max(time.Duration(0), time.Until(deadline))
		n, err := unix.Poll(fd, int((remaining+time.Millisecond-1)/time.Millisecond))
		if err == unix.EINTR {
			continue
		}
		if err != nil {
			return err
		}
		if n > 0 {
			return nil
		}
		// The process may have been suspended between poll returning and handling
		// its timeout. Check for already-arrived input before dropping the paste.
		n, err = unix.Poll(fd, 0)
		if err == unix.EINTR {
			continue
		}
		if err != nil {
			return err
		}
		if n == 0 {
			return os.ErrDeadlineExceeded
		}
		return nil
	}
}
