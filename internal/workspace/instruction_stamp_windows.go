package workspace

import (
	"os"
	"unsafe"

	"golang.org/x/sys/windows"
)

func instructionFileMetadata(f *os.File, info os.FileInfo) (uint64, uint64, uint64, uint64) {
	handle := windows.Handle(f.Fd())
	var file windows.ByHandleFileInformation
	var basic struct {
		Creation, Access, Write, Change windows.Filetime
		Attributes                      uint32
		Padding                         uint32
	}
	var inode, change uint64
	if windows.GetFileInformationByHandle(handle, &file) == nil {
		inode = uint64(file.FileIndexHigh)<<32 | uint64(file.FileIndexLow)
	}
	if windows.GetFileInformationByHandleEx(handle, windows.FileBasicInfo, (*byte)(unsafe.Pointer(&basic)), uint32(unsafe.Sizeof(basic))) == nil {
		change = uint64(basic.Change.Nanoseconds())
	}
	return uint64(info.Size()), uint64(info.ModTime().UnixNano()), change, inode
}
