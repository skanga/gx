package mcp

import (
	"os"
	"syscall"
)

func hasHardLinks(f *os.File, _ os.FileInfo) (bool, error) {
	var info syscall.ByHandleFileInformation
	err := syscall.GetFileInformationByHandle(syscall.Handle(f.Fd()), &info)
	return info.NumberOfLinks > 1, err
}
