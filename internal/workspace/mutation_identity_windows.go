package workspace

import (
	"os"
	"syscall"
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
