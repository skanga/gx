package filelock

import (
	"errors"
	"os"
	"syscall/js"
)

// Capture the same filesystem object as Go syscall at instance startup.
var browserFS = js.Global().Get("fs")

func supportsLocks() bool { return browserFS.Get("gxTryLock").Type() == js.TypeFunction }

func tryBrowserLock(f *os.File, shared bool) error {
	if !supportsLocks() {
		return errors.ErrUnsupported
	}
	if !browserFS.Call("gxTryLock", int(f.Fd()), shared).Bool() {
		return ErrBusy
	}
	return nil
}

func Try(path string) (*os.File, error) {
	if !supportsLocks() {
		return nil, errors.ErrUnsupported
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	if err := TryExclusive(f); err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

func Held(path string) (bool, error) {
	f, err := os.Open(path)
	if err != nil {
		return false, err
	}
	defer f.Close()
	err = TryShared(f)
	if errors.Is(err, ErrBusy) {
		return true, nil
	}
	return false, err
}

func TryShared(f *os.File) error { return tryBrowserLock(f, true) }

func lockDirectory() (string, error) {
	if !supportsLocks() {
		return "", errors.ErrUnsupported
	}
	const path = "/tmp/gx-edit-locks"
	return path, os.MkdirAll(path, 0700)
}

func SyncDir(path string) error {
	dir, err := os.Open(path)
	if err != nil {
		return err
	}
	defer dir.Close()
	return dir.Sync()
}

func TryExclusive(f *os.File) error { return tryBrowserLock(f, false) }
