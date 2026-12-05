//go:build unix

package mcp

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"gx/internal/filelock"
)

// A short socket path also works with long profile names on macOS.
func ownerPath(storage string) (string, error) {
	dir := filepath.Join("/tmp", fmt.Sprintf("gx-mcp-%d", os.Getuid()))
	if err := os.Mkdir(dir, 0700); err != nil && !errors.Is(err, os.ErrExist) {
		return "", err
	}
	info, err := os.Lstat(dir)
	if err != nil {
		return "", err
	}
	if !info.IsDir() || info.Mode().Perm()&0077 != 0 || info.Sys().(*syscall.Stat_t).Uid != uint32(os.Getuid()) {
		return "", errors.New("unsafe MCP owner directory")
	}
	abs, err := filepath.Abs(storage)
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, fmt.Sprintf("%x", sha256.Sum256([]byte(abs)))[:40]+".sock"), nil
}

func openShared(parent context.Context, storage, cwd string, s *Server) (*connection, error) {
	path, err := ownerPath(storage)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(parent, startupTimeout(s))
	defer cancel()
	for {
		var dial net.Dialer
		peer, err := dial.DialContext(ctx, "unix", path)
		if err == nil {
			return sharedConnection(peer, attachment{Launch: stdioLaunch(cwd, s), Name: s.Name, Source: s.Source, Workspace: cwd, Startup: startupTimeout(s)}), nil
		}
		if errors.Is(err, syscall.EPERM) || errors.Is(err, syscall.EACCES) {
			return nil, nil
		}
		if !errors.Is(err, syscall.ECONNREFUSED) && !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
		err = startOwner(path, storage)
		if err != nil && !errors.Is(err, filelock.ErrBusy) {
			if errors.Is(err, syscall.EPERM) {
				return nil, nil
			}
			return nil, err
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(10 * time.Millisecond):
		}
	}
}

func startOwner(path, storage string) error {
	lock, err := filelock.Try(path + ".lock")
	if err != nil {
		return err
	}
	defer lock.Close()
	if err = os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		return err
	}
	defer listener.Close()
	listener.SetUnlinkOnClose(false)
	fd, err := listener.File()
	if err != nil {
		return err
	}
	defer fd.Close()
	executable, err := os.Executable()
	if err != nil {
		return err
	}
	cmd := exec.Command(executable, "--gx-internal-mcp-owner", storage)
	cmd.ExtraFiles = []*os.File{fd, lock}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err = cmd.Start(); err != nil {
		return err
	}
	go cmd.Wait()
	return nil
}

func ServeOwner(storage string) error {
	path, err := ownerPath(storage)
	if err != nil {
		return err
	}
	fd := os.NewFile(3, "listener")
	lock := os.NewFile(4, "owner lock")
	if fd == nil || lock == nil {
		return errors.New("missing inherited MCP owner descriptors")
	}
	defer lock.Close()
	syscall.CloseOnExec(4)
	listener, err := net.FileListener(fd)
	fd.Close()
	if err != nil {
		return err
	}
	defer listener.Close()
	if listener.Addr().Network() != "unix" || listener.Addr().String() != path {
		return errors.New("invalid inherited MCP owner socket")
	}
	defer os.Remove(path)
	owner := sharedOwner{servers: make(map[[32]byte]*ownedServer)}
	var mu sync.Mutex
	active := 0
	socket := listener.(*net.UnixListener)
	socket.SetDeadline(time.Now().Add(5 * time.Second))
	for {
		peer, err := socket.Accept()
		mu.Lock()
		if timeout, ok := err.(net.Error); ok && timeout.Timeout() {
			idle := active == 0
			mu.Unlock()
			if idle {
				return nil
			}
			continue
		}
		if err != nil {
			mu.Unlock()
			return err
		}
		active++
		socket.SetDeadline(time.Time{})
		mu.Unlock()
		go func() {
			owner.serve(peer)
			mu.Lock()
			active--
			if active == 0 {
				socket.SetDeadline(time.Now().Add(300 * time.Millisecond))
			}
			mu.Unlock()
		}()
	}
}
