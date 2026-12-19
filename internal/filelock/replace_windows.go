package filelock

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
)

// ReplacePath uses POSIX replacement semantics for open executable images
// and directory links. Open the link itself without following its target.
func ReplacePath(source, target string) error {
	from, err := windows.UTF16PtrFromString(source)
	if err != nil {
		return err
	}
	name, err := windows.UTF16FromString(target)
	if err != nil {
		return err
	}
	h, err := windows.CreateFile(from, windows.DELETE,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil,
		windows.OPEN_EXISTING, windows.FILE_FLAG_OPEN_REPARSE_POINT|windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
	if err != nil {
		return &os.PathError{Op: "open replacement", Path: source, Err: err}
	}

	type renameInfo struct {
		flags  uint32
		root   windows.Handle
		length uint32
		name   [1]uint16
	}
	buf := make([]byte, int(unsafe.Sizeof(renameInfo{}))+2*len(name))
	header := (*renameInfo)(unsafe.Pointer(&buf[0]))
	header.flags = windows.FILE_RENAME_REPLACE_IF_EXISTS | windows.FILE_RENAME_POSIX_SEMANTICS
	header.length = uint32(2 * (len(name) - 1))
	copy(unsafe.Slice(&header.name[0], len(name)), name)
	err = windows.SetFileInformationByHandle(h, windows.FileRenameInfoEx, &buf[0], uint32(len(buf)))
	windows.CloseHandle(h)
	if err != nil {
		if strings.EqualFold(filepath.Ext(target), ".exe") && (errors.Is(err, windows.ERROR_ACCESS_DENIED) || errors.Is(err, windows.ERROR_SHARING_VIOLATION)) {
			return replaceRunning(source, target)
		}
		return &os.LinkError{Op: "replace", Old: source, New: target, Err: err}
	}
	return nil
}

// Windows can deny replacing a mapped executable even with POSIX semantics.
// Move the old image aside, then publish without overwriting a competing file.
// A mapped image may remain in the backup directory until the old process exits.
func replaceRunning(source, target string) error {
	for _, path := range []string{source, target} {
		info, err := os.Lstat(path)
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return &os.PathError{Op: "replace", Path: path, Err: os.ErrInvalid}
		}
	}
	dir, err := os.MkdirTemp(filepath.Dir(target), ".gx-previous-")
	if err != nil {
		return err
	}
	defer os.Remove(dir)
	backup := filepath.Join(dir, "gx.exe")
	if err = os.Rename(target, backup); err != nil {
		return err
	}
	if err = moveNew(source, target); err != nil {
		if rollback := moveNew(backup, target); rollback != nil {
			return errors.Join(err, rollback)
		}
		return err
	}
	_ = os.Remove(backup)
	return nil
}

func moveNew(source, target string) error {
	from, err := windows.UTF16PtrFromString(source)
	if err != nil {
		return err
	}
	to, err := windows.UTF16PtrFromString(target)
	if err != nil {
		return err
	}
	if err = windows.MoveFile(from, to); err != nil {
		return &os.LinkError{Op: "move", Old: source, New: target, Err: err}
	}
	return nil
}
