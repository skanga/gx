package session

import (
	"errors"
	"golang.org/x/sys/windows"
	"os"
	"syscall"
	"time"
)

// Another gx process may atomically replace a snapshot while its header is
// being listed. Ordinary os.Open handles do not share deletion on Windows.
func openForListing(path string) (*os.File, error) {
	name, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return nil, err
	}
	h, err := syscall.CreateFile(name, syscall.GENERIC_READ,
		syscall.FILE_SHARE_READ|syscall.FILE_SHARE_WRITE|syscall.FILE_SHARE_DELETE,
		nil, syscall.OPEN_EXISTING, syscall.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(h), path), nil
}

// Windows can temporarily deny replacement while another process is reading
// the snapshot. Retry the same fully written file so readers always see a
// complete turn. Persistent permission errors still reach the caller.
func replaceSnapshot(from, to string) error {
	deadline := time.Now().Add(500 * time.Millisecond)
	for delay := 5 * time.Millisecond; ; delay = min(delay*2, 50*time.Millisecond) {
		err := os.Rename(from, to)
		if !errors.Is(err, windows.ERROR_ACCESS_DENIED) && !errors.Is(err, windows.ERROR_SHARING_VIOLATION) {
			return err
		}
		remaining := time.Until(deadline)
		if remaining <= 0 {
			return err
		}
		time.Sleep(min(delay, remaining))
	}
}
