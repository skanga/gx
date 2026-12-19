package filelock

import (
	"os"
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
	defer windows.CloseHandle(h)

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
	if err := windows.SetFileInformationByHandle(h, windows.FileRenameInfoEx, &buf[0], uint32(len(buf))); err != nil {
		return &os.LinkError{Op: "replace", Old: source, New: target, Err: err}
	}
	return nil
}
