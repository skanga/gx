package filelock

import (
	"errors"
	"os"

	"golang.org/x/sys/windows"
)

// Keep the lock file open for identity checks and directory renames. The
// byte-range lock excludes other writers and permits shared readers to probe.
func Try(path string) (*os.File, error) {
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return nil, err
	}
	h, err := windows.CreateFile(name, windows.GENERIC_READ|windows.GENERIC_WRITE, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil, windows.OPEN_ALWAYS, windows.FILE_ATTRIBUTE_NORMAL, 0)
	if errors.Is(err, windows.ERROR_SHARING_VIOLATION) {
		return nil, ErrBusy
	}
	if err != nil {
		return nil, err
	}
	f := os.NewFile(uintptr(h), path)
	if err := TryExclusive(f); err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

// Windows does not expose the POSIX directory fsync operation.
func SyncDir(path string) error { return nil }

func Held(path string) (bool, error) {
	f, err := os.Open(path)
	if errors.Is(err, windows.ERROR_SHARING_VIOLATION) {
		return true, nil
	}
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

func TryShared(f *os.File) error { return tryLock(f, 0) }

func tryLock(f *os.File, flags uint32) error {
	err := windows.LockFileEx(windows.Handle(f.Fd()), flags|windows.LOCKFILE_FAIL_IMMEDIATELY, 0, 1, 0, &windows.Overlapped{})
	if errors.Is(err, windows.ERROR_LOCK_VIOLATION) {
		return ErrBusy
	}
	return err
}

func TryExclusive(f *os.File) error { return tryLock(f, windows.LOCKFILE_EXCLUSIVE_LOCK) }
