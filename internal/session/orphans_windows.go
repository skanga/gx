package session

import (
	"context"
	"os"
	"path/filepath"

	"golang.org/x/sys/windows"
)

func openSweepChild(parent *os.File, name string) (*os.File, error) {
	return openSweepDir(filepath.Join(parent.Name(), name))
}

// Pin the directory against renames during the sweep and reject junctions.
func openSweepDir(path string) (*os.File, error) {
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return nil, err
	}
	h, err := windows.CreateFile(name, windows.GENERIC_READ, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE, nil, windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS|windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		return nil, err
	}
	var info windows.ByHandleFileInformation
	err = windows.GetFileInformationByHandle(h, &info)
	if err == nil && (info.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 || info.FileAttributes&windows.FILE_ATTRIBUTE_DIRECTORY == 0) {
		err = unsafeSweepDir(path)
	}
	if err != nil {
		windows.CloseHandle(h)
		return nil, err
	}
	return os.NewFile(uintptr(h), path), nil
}

func removeSideDir(ctx context.Context, parent *os.File, name string, expected os.FileInfo) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	path := filepath.Join(parent.Name(), name)
	current, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !current.IsDir() || !os.SameFile(current, expected) || !current.ModTime().Equal(expected.ModTime()) {
		return unsafeSweepDir(path)
	}
	return os.RemoveAll(path)
}
