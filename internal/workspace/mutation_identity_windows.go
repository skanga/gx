package workspace

import (
	"os"
	"syscall"

	"golang.org/x/sys/windows"
)

func mutationIdentity(path string, info os.FileInfo) (mutationID, error) {
	f, err := os.Open(path)
	if err != nil {
		return mutationID{}, err
	}
	defer f.Close()
	actual, err := f.Stat()
	if err != nil {
		return mutationID{}, err
	}
	if !os.SameFile(info, actual) {
		return mutationID{}, errMutationChanged
	}
	var record syscall.ByHandleFileInformation
	if err := syscall.GetFileInformationByHandle(syscall.Handle(f.Fd()), &record); err != nil {
		return mutationID{}, err
	}
	return mutationID{inode: uint64(record.FileIndexHigh)<<32 | uint64(record.FileIndexLow)}, nil
}

// File.Stat reads identity from the open handle. Windows os.Stat may look up
// its file ID by path later, after the approval prompt has been answered.
func visionFileInfo(path string) (os.FileInfo, error) {
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return nil, err
	}
	h, err := windows.CreateFile(name, windows.FILE_READ_ATTRIBUTES,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil,
		windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS|windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		return nil, &os.PathError{Op: "stat", Path: path, Err: err}
	}
	f := os.NewFile(uintptr(h), path)
	defer f.Close()
	return f.Stat()
}
