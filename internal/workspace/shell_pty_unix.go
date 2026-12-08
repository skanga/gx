//go:build linux || darwin || freebsd || netbsd || openbsd || dragonfly

package workspace

import (
	"errors"
	"io"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"syscall"

	"time"

	"github.com/creack/pty"
	"golang.org/x/sys/unix"
)

const supportsShellTTY = true
const supportsShellProfiles = true

// The capture shell must have no controlling terminal. Reap its session
// before waiting for the leader so its PID still identifies this session.
func configureCaptureSession(cmd *exec.Cmd) { cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true} }
func endCaptureSession(cmd *exec.Cmd) {
	pid := cmd.Process.Pid
	cmd.Process.Signal(unix.SIGSTOP)
	killPTYChildren(pid)
	unix.Kill(-pid, unix.SIGKILL)
}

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
	// Interactive shells create a new process group for each job. Preserve
	// group cancellation and include the other groups in our PTY session.
	cancelGroup := cmd.Cancel
	cmd.Cancel = func() error {
		pid := cmd.Process.Pid
		if err := cmd.Process.Signal(unix.SIGSTOP); err != nil {
			return err
		}
		killPTYChildren(pid)
		return cancelGroup()
	}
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
	// The session leader has been reaped. A descendant that ignored TERM
	// or kept the slave open still belongs to this terminal session.
	if _, lookupErr := unix.Getsid(job.process.Pid); errors.Is(lookupErr, unix.ESRCH) {
		killPTYChildren(job.process.Pid)
	}
	// Descendants can retain the slave after the original command exits.
	input.SetReadDeadline(time.Now().Add(time.Second))
	readErr := <-drained
	if err == nil && readErr != nil && !errors.Is(readErr, unix.EIO) && !errors.Is(readErr, os.ErrDeadlineExceeded) {
		return readErr
	}
	return err
}

// killPTYChildren signals only current members of the session created by
// Setsid above. Freeze each member before killing any of them so a shell
// waiting for a foreground job cannot advance to its next command.
func killPTYChildren(sessionID int) {
	var pids []int
	if runtime.GOOS == "linux" {
		entries, err := os.ReadDir("/proc")
		if err != nil {
			return
		}
		for _, entry := range entries {
			if pid, err := strconv.Atoi(entry.Name()); err == nil && pid > 0 {
				pids = append(pids, pid)
			}
		}
	} else {
		cmd := exec.Command("/bin/ps", "-ax", "-o", "pid=")
		cmd.Env = []string{"LC_ALL=C", "PATH=/usr/bin:/bin"}
		out, err := cmd.Output()
		if err != nil {
			return
		}
		for _, field := range strings.Fields(string(out)) {
			if pid, err := strconv.Atoi(field); err == nil && pid > 0 {
				pids = append(pids, pid)
			}
		}
	}
	members := pids[:0]
	for _, pid := range pids {
		if pid == sessionID {
			continue
		}
		if sid, err := unix.Getsid(pid); err == nil && sid == sessionID && unix.Kill(pid, unix.SIGSTOP) == nil {
			members = append(members, pid)
		}
	}
	for _, pid := range members {
		if sid, err := unix.Getsid(pid); err == nil && sid == sessionID {
			unix.Kill(pid, unix.SIGKILL)
		}
	}
}
