//go:build linux || darwin || freebsd || openbsd || netbsd || dragonfly

package filelock

import (
	"os"
	"syscall"
)

// Try acquires a nonblocking exclusive lock. Close the file to release it.
func Try(path string) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	if err = TryExclusive(f); err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}
func SyncDir(path string) error {
	dir, err := os.Open(path)
	if err != nil {
		return err
	}
	defer dir.Close()
	return dir.Sync()
}

// Held observes an existing lease without creating a file. Readers share
// their probe so they cannot make another observer report a live owner.
func Held(path string) (bool, error) {
	// Opening a replaced lock file must not wait for a FIFO writer.
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return false, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return false, err
	}
	if !info.Mode().IsRegular() {
		return false, &os.PathError{Op: "lock", Path: path, Err: syscall.EINVAL}
	}
	err = syscall.Flock(int(f.Fd()), syscall.LOCK_SH|syscall.LOCK_NB)
	if err == syscall.EWOULDBLOCK {
		return true, nil
	}
	return false, err
}

// TryShared pins an already opened file until the caller closes it.
func TryShared(f *os.File) error {
	return tryLock(f, syscall.LOCK_SH)
}

func TryExclusive(f *os.File) error { return tryLock(f, syscall.LOCK_EX) }

func tryLock(f *os.File, mode int) error {
	err := syscall.Flock(int(f.Fd()), mode|syscall.LOCK_NB)
	if err == syscall.EWOULDBLOCK {
		return ErrBusy
	}
	return err
}
