//go:build !windows

package main

import (
	"context"
	"errors"
	"os"
	"os/signal"
	"runtime"
	"syscall"
	"time"

	"github.com/charmbracelet/x/term"
	"golang.org/x/sys/unix"
)

func loginTerminalGone() bool {
	return terminalHungUp(os.Stdin) || terminalHungUp(os.Stdout) || terminalHungUp(os.Stderr)
}

func terminalHungUp(f *os.File) bool {
	tty := term.IsTerminal(f.Fd())
	if runtime.GOOS == "linux" {
		// Linux stops recognizing the slave as a tty after the master closes.
		if tty {
			return false
		}
		info, err := f.Stat()
		if err != nil || info.Mode()&os.ModeCharDevice == 0 {
			return false
		}
		null, err := os.Stat(os.DevNull)
		if err == nil && os.SameFile(info, null) {
			return false
		}
	} else if !tty {
		return false
	}
	fds := []unix.PollFd{{Fd: int32(f.Fd()), Events: unix.POLLOUT}}
	if _, err := unix.Poll(fds, 0); err == nil && fds[0].Revents&(unix.POLLHUP|unix.POLLERR|unix.POLLNVAL) != 0 {
		return true
	}
	return false
}

// Losing a detached pty does not deliver SIGHUP. Check the descriptors without
// consuming pasted input, including when only stdout is attached to the terminal.
func watchLoginTerminal(parent context.Context, run func(context.Context) error) error {
	hup := make(chan os.Signal, 1)
	if !signal.Ignored(syscall.SIGHUP) {
		signal.Notify(hup, syscall.SIGHUP)
		defer signal.Stop(hup)
	}
	if loginTerminalGone() {
		return errTerminalHangup
	}
	ctx, cancel := context.WithCancelCause(parent)
	done := make(chan struct{})
	go func() {
		defer close(done)
		tick := time.NewTicker(100 * time.Millisecond)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-hup:
				cancel(errTerminalHangup)
				return
			case <-tick.C:
				if loginTerminalGone() {
					cancel(errTerminalHangup)
					return
				}
			}
		}
	}()
	err := run(ctx)
	cancel(nil)
	<-done
	if errors.Is(context.Cause(ctx), errTerminalHangup) || loginTerminalGone() {
		return errTerminalHangup
	}
	select {
	case <-hup:
		return errTerminalHangup
	default:
		return err
	}
}
