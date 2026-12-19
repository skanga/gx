//go:build !windows && !js

package terminal

import (
	"io"
	"os"
	"os/signal"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

var watchedSignals = []os.Signal{os.Interrupt, syscall.SIGTERM, syscall.SIGHUP, syscall.SIGWINCH}

func stopForJobControl() error {
	// A terminal hosting gx directly has no shell job to foreground.
	pgid, err := unix.Getpgid(0)
	if err != nil {
		return err
	}
	if sid, err := unix.Getsid(0); err == nil && sid == pgid {
		return nil
	}
	// A process-directed stop can land on a different Go thread after Kill
	// returns. Keep the tty cooked until the foreground shell continues us.
	continued := make(chan os.Signal, 1)
	signal.Notify(continued, syscall.SIGCONT)
	defer signal.Stop(continued)
	if err := syscall.Kill(os.Getpid(), syscall.SIGSTOP); err != nil {
		return err
	}
	<-continued
	return nil
}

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

func exitHangup() error { return ExitSignal(syscall.SIGHUP) }
