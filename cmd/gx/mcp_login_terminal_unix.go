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
	for _, f := range []*os.File{os.Stdin, os.Stdout, os.Stderr} {
		tty := term.IsTerminal(f.Fd())
		if runtime.GOOS == "linux" {
			// Linux stops recognizing the slave as a tty after the master closes.
			if tty {
				continue
			}
			info, err := f.Stat()
			if err != nil || info.Mode()&os.ModeCharDevice == 0 {
				continue
			}
			null, err := os.Stat(os.DevNull)
			if err == nil && os.SameFile(info, null) {
				continue
			}
		} else if !tty {
			continue
		}
		fds := []unix.PollFd{{Fd: int32(f.Fd()), Events: unix.POLLOUT}}
		if _, err := unix.Poll(fds, 0); err == nil && fds[0].Revents&(unix.POLLHUP|unix.POLLERR|unix.POLLNVAL) != 0 {
			return true
		}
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
		return errLoginHangup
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
				cancel(errLoginHangup)
				return
			case <-tick.C:
				if loginTerminalGone() {
					cancel(errLoginHangup)
					return
				}
			}
		}
	}()
	err := run(ctx)
	cancel(nil)
	<-done
	if errors.Is(context.Cause(ctx), errLoginHangup) || loginTerminalGone() {
		return errLoginHangup
	}
	select {
	case <-hup:
		return errLoginHangup
	default:
		return err
	}
}
