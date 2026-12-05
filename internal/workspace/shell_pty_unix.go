//go:build linux || darwin || freebsd || netbsd || openbsd || dragonfly

package workspace

import (
	"errors"
	"io"
	"os"
	"os/exec"
	"time"

	"github.com/creack/pty"
	"golang.org/x/sys/unix"
)

const supportsShellTTY = true

func runShellTTY(cmd *exec.Cmd, job *shellJob) error {
	master, slave, err := pty.Open()
	if err != nil {
		return err
	}
	defer slave.Close()
	// The PTY package uses Fd for its ioctls. Rewrap a nonblocking
	// descriptor so Go's poller supports interruptible reads and writes.
	fd, err := unix.FcntlInt(master.Fd(), unix.F_DUPFD_CLOEXEC, 0)
	master.Close()
	if err != nil {
		return err
	}
	if err := unix.SetNonblock(fd, true); err != nil {
		unix.Close(fd)
		return err
	}
	input := os.NewFile(uintptr(fd), "shell-pty")
	defer input.Close()
	if err := pty.Setsize(slave, &pty.Winsize{Rows: 24, Cols: 80}); err != nil {
		return err
	}
	cmd.Stdin, cmd.Stdout, cmd.Stderr = slave, slave, slave
	cmd.SysProcAttr.Setpgid = false
	cmd.SysProcAttr.Setsid = true
	cmd.SysProcAttr.Setctty = true
	if err := cmd.Start(); err != nil {
		return err
	}
	slave.Close()
	job.input = input
	job.process = cmd.Process
	close(job.started)
	drained := make(chan error, 1)
	go func() { _, err := io.Copy(job, input); drained <- err }()
	err = cmd.Wait()
	// Descendants can retain the slave after the original command exits.
	input.SetReadDeadline(time.Now().Add(time.Second))
	readErr := <-drained
	if err == nil && readErr != nil && !errors.Is(readErr, unix.EIO) && !errors.Is(readErr, os.ErrDeadlineExceeded) {
		return readErr
	}
	return err
}
