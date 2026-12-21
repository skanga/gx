//go:build linux || darwin || freebsd || openbsd || netbsd || dragonfly

package runner

import (
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"
	"gx/internal/filelock"
	"gx/internal/safepath"
)

func consentDir(parent *os.File, name string) (*os.File, error) {
	fd := int(parent.Fd())
	if err := unix.Mkdirat(fd, name, 0700); err != nil && !errors.Is(err, unix.EEXIST) {
		return nil, &os.PathError{Op: "mkdirat", Path: filepath.Join(parent.Name(), name), Err: err}
	}
	child, err := unix.Openat(fd, name, unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC|unix.O_RDONLY, 0)
	if err != nil {
		return nil, &os.PathError{Op: "openat", Path: filepath.Join(parent.Name(), name), Err: err}
	}
	return os.NewFile(uintptr(child), filepath.Join(parent.Name(), name)), nil
}

// Keep temp creation, rename and cleanup relative to the same open directory.
func replaceRecord(dir *os.File, name string, b []byte) error {
	var nonce [16]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return err
	}
	tmp := fmt.Sprintf(".%s.tmp.%x", name, nonce)
	fd := int(dir.Fd())
	handle, err := unix.Openat(fd, tmp, unix.O_CREAT|unix.O_EXCL|unix.O_WRONLY|unix.O_CLOEXEC, 0600)
	if err != nil {
		return &os.PathError{Op: "create", Path: filepath.Join(dir.Name(), tmp), Err: err}
	}
	defer unix.Unlinkat(fd, tmp, 0)
	f := os.NewFile(uintptr(handle), tmp)
	_, err = f.Write(b)
	if err == nil {
		err = f.Sync()
	}
	if err = errors.Join(err, f.Close()); err != nil {
		return err
	}
	if err = unix.Renameat(fd, tmp, fd, name); err != nil {
		return &os.LinkError{Op: "renameat", Old: filepath.Join(dir.Name(), tmp), New: filepath.Join(dir.Name(), name), Err: err}
	}
	return dir.Sync()
}

func tryRunnerLock(dir *os.File, name string) (*os.File, error) {
	const flags = unix.O_RDWR | unix.O_CLOEXEC | unix.O_NOFOLLOW | unix.O_NONBLOCK
	dirFD := int(dir.Fd())
	fd, err := unix.Openat(dirFD, name, flags|unix.O_CREAT|unix.O_EXCL, 0600)
	if errors.Is(err, unix.EEXIST) || errors.Is(err, unix.ENOENT) {
		// A concurrent creator may already have installed the lock.
		fd, err = unix.Openat(dirFD, name, flags, 0)
	}
	if err != nil {
		return nil, &os.PathError{Op: "open lock", Path: filepath.Join(dir.Name(), name), Err: err}
	}
	f := os.NewFile(uintptr(fd), filepath.Join(dir.Name(), name))
	info, err := f.Stat()
	if err == nil && !info.Mode().IsRegular() {
		err = errors.New("invalid sandbox config lock")
	}
	if err == nil {
		err = unix.Flock(fd, unix.LOCK_EX|unix.LOCK_NB)
	}
	if err != nil {
		f.Close()
		if errors.Is(err, unix.EWOULDBLOCK) {
			return nil, filelock.ErrBusy
		}
		return nil, &os.PathError{Op: "lock", Path: f.Name(), Err: err}
	}
	return f, nil
}

// Remove relative to a pinned directory. Open subdirectories without following
// links, including when an entry is replaced during traversal.
func removeStateEntry(dir *os.File, name string) error {
	fd := int(dir.Fd())
	err := unix.Unlinkat(fd, name, 0)
	if err == nil || errors.Is(err, unix.ENOENT) {
		return nil
	}
	if !errors.Is(err, unix.EISDIR) && !errors.Is(err, unix.EPERM) {
		return err
	}
	handle, err := unix.Openat(fd, name, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return err
	}
	child := os.NewFile(uintptr(handle), name)
	defer child.Close()
	for {
		names, err := child.Readdirnames(128)
		for _, entry := range names {
			if err := removeStateEntry(child, entry); err != nil {
				return err
			}
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
	}
	return unix.Unlinkat(fd, name, unix.AT_REMOVEDIR)
}

func removeStateFile(dir *os.File, name string) error {
	err := unix.Unlinkat(int(dir.Fd()), name, 0)
	if errors.Is(err, unix.ENOENT) {
		return nil
	}
	return err
}

func syncLink(path string) (string, error) {
	parent, err := safepath.Open(filepath.Dir(path), true)
	if err != nil {
		return "", err
	}
	defer parent.Close()
	for size := 256; size <= 65536; size *= 2 {
		buf := make([]byte, size)
		n, err := unix.Readlinkat(int(parent.Fd()), filepath.Base(path), buf)
		if err != nil {
			return "", err
		}
		if n < size {
			return string(buf[:n]), nil
		}
	}
	return "", errors.New("symlink target too long")
}

func newBackTemp(parent *os.File, name string, mode os.FileMode) (*os.File, error) {
	fd, err := unix.Openat(int(parent.Fd()), name, unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_WRONLY|unix.O_CLOEXEC, uint32(mode))
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(fd), name), nil
}
func installBackTemp(parent *os.File, tmp, base string, existing bool) error {
	fd := int(parent.Fd())
	if existing {
		return unix.Renameat(fd, tmp, fd, base)
	}
	return unix.Linkat(fd, tmp, fd, base, 0)
}
