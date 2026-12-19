//go:build !linux && !darwin && !windows

package safepath

import (
	"errors"
	"os"
	"path/filepath"
)

// Verify the opened identity and the canonical path on either side of open.
func Open(path string, directory bool) (*os.File, error) {
	canonical, err := filepath.EvalSymlinks(path)
	if err != nil {
		return nil, err
	}
	if canonical != path {
		return nil, errors.New("file location changed")
	}
	before, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if directory && !before.IsDir() || !directory && !before.Mode().IsRegular() {
		return nil, errors.New("invalid file type")
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	opened, err := f.Stat()
	canonical, resolveErr := filepath.EvalSymlinks(path)
	if err != nil || resolveErr != nil || canonical != path || !os.SameFile(before, opened) {
		f.Close()
		return nil, errors.New("file location changed")
	}
	return f, nil
}
