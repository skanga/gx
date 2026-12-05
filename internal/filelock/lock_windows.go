package filelock

import (
	"os"
	"syscall"
)

// Try acquires a nonblocking exclusive lock. Close the file to release it.
func Try(path string) (*os.File, error) {
	name, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return nil, err
	}
	h, err := syscall.CreateFile(name, syscall.GENERIC_READ|syscall.GENERIC_WRITE, 0, nil, syscall.OPEN_ALWAYS, syscall.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		const sharingViolation = syscall.Errno(32)
		if err == sharingViolation {
			return nil, ErrBusy
		}
		return nil, err
	}
	return os.NewFile(uintptr(h), path), nil
}

// Windows does not expose the POSIX directory fsync operation.
func SyncDir(path string) error { return nil }
