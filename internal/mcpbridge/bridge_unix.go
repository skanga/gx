//go:build linux || darwin

package mcpbridge

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"
)

// The inherited datagram endpoint belongs to one command. Concurrent clients
// pass a private reply socket with their request, so replies cannot interleave.
func pair(kind int) (*os.File, *os.File, error) {
	syscall.ForkLock.RLock()
	fds, err := unix.Socketpair(unix.AF_UNIX, kind, 0)
	if err == nil {
		for _, fd := range fds {
			unix.CloseOnExec(fd)
		}
	}
	syscall.ForkLock.RUnlock()
	if err != nil {
		return nil, nil, err
	}
	if err := unix.SetNonblock(fds[0], true); err != nil {
		unix.Close(fds[0])
		unix.Close(fds[1])
		return nil, nil, err
	}
	left := os.NewFile(uintptr(fds[0]), "gx-mcp-receiver")
	right := os.NewFile(uintptr(fds[1]), "gx-mcp-sender")
	return left, right, nil
}

func New() (*Bridge, error) {
	// A named endpoint also works from programs that close inherited files
	// when spawning gx. Restricted runtimes may allow only socket pairs.
	dir, err := os.MkdirTemp("", "gx-mcp-")
	if err == nil {
		b, listenErr := listenLocal("unix", filepath.Join(dir, "call.sock"))
		if listenErr == nil {
			stop := b.close
			b.close = func() { stop(); os.Remove(dir) }
			return b, nil
		}
		os.Remove(dir)
	}
	host, child, err := pair(unix.SOCK_DGRAM)
	if err != nil {
		return nil, err
	}
	requests := make(chan Request, pendingRequests)
	finished := make(chan struct{})
	done := make(chan struct{})
	raw, err := host.SyscallConn()
	if err != nil {
		host.Close()
		child.Close()
		return nil, err
	}
	go func() {
		defer close(finished)
		payload := make([]byte, maxRequest)
		control := make([]byte, unix.CmsgSpace(4))
		for {
			var n, oob, flags int
			var recvErr error
			var fds []int
			err := raw.Read(func(fd uintptr) bool {
				syscall.ForkLock.RLock()
				defer syscall.ForkLock.RUnlock()
				n, oob, flags, _, recvErr = unix.Recvmsg(int(fd), payload, control, unix.MSG_DONTWAIT)
				if recvErr != nil {
					return recvErr != unix.EAGAIN && recvErr != unix.EWOULDBLOCK && recvErr != unix.EINTR
				}
				messages, _ := unix.ParseSocketControlMessage(control[:oob])
				for _, m := range messages {
					rights, _ := unix.ParseUnixRights(&m)
					for _, fd := range rights {
						unix.CloseOnExec(fd)
						fds = append(fds, fd)
					}
				}
				return true
			})
			if err != nil || recvErr != nil {
				return
			}
			var req Request
			if len(fds) != 1 || flags&(unix.MSG_TRUNC|unix.MSG_CTRUNC) != 0 || json.Unmarshal(payload[:n], &req) != nil {
				for _, fd := range fds {
					unix.Close(fd)
				}
				continue
			}
			var stat unix.Stat_t
			fd := fds[0]
			if unix.Fstat(fd, &stat) != nil || stat.Mode&unix.S_IFMT != unix.S_IFSOCK || unix.SetNonblock(fd, true) != nil {
				unix.Close(fd)
				continue
			}
			conn := os.NewFile(uintptr(fd), "gx-mcp-reply")
			req.reply = conn
			select {
			case requests <- req:
			case <-done:
				conn.Close()
				return
			}
		}
	}()
	return &Bridge{Requests: requests, attach: func(cmd *exec.Cmd) {
		cmd.Env = append(cmd.Env, Env+"="+strconv.Itoa(3+len(cmd.ExtraFiles)))
		cmd.ExtraFiles = append(cmd.ExtraFiles, child)
	}, close: func() {
		close(done)
		host.Close()
		child.Close()
		<-finished
		discardPending(requests)
	}}, nil
}

func dial(ctx context.Context, req Request) (channel, error) {
	if strings.HasPrefix(os.Getenv(Env), "unix:") {
		return dialLocal(ctx, req)
	}
	fd, err := strconv.Atoi(os.Getenv(Env))
	if err != nil || fd < 3 {
		return nil, errors.New(outside)
	}
	payload, err := json.Marshal(req)
	if err != nil || len(payload) > maxRequest {
		return nil, errors.New("invalid MCP lookup")
	}
	conn, reply, err := pair(unix.SOCK_STREAM)
	if err != nil {
		return nil, err
	}
	defer reply.Close()
	deadline := time.Now().Add(2 * time.Minute)
	for {
		err = unix.Sendmsg(fd, payload, unix.UnixRights(int(reply.Fd())), nil, unix.MSG_DONTWAIT)
		if err == nil {
			return conn, nil
		}
		if (err != unix.EAGAIN && err != unix.EWOULDBLOCK && err != unix.EINTR) || ctx.Err() != nil || time.Now().After(deadline) {
			conn.Close()
			return nil, err
		}
		_, err = unix.Poll([]unix.PollFd{{Fd: int32(fd), Events: unix.POLLOUT}}, 100)
		if err != nil && err != unix.EINTR {
			conn.Close()
			return nil, err
		}
	}
}
