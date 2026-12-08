package runner

import (
	"errors"
	"os"
	"path/filepath"

	"gx/internal/filelock"
	"gx/internal/safepath"
)

func consentDir(dir *os.File, name string) (*os.File, error) {
	path := filepath.Join(dir.Name(), name)
	if err := os.Mkdir(path, 0700); err != nil && !errors.Is(err, os.ErrExist) {
		return nil, err
	}
	return safepath.Open(path, true)
}

func replaceRecord(dir *os.File, name string, b []byte) error {
	f, err := os.CreateTemp(dir.Name(), "."+name+".tmp.")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(b)
	if err == nil {
		err = f.Sync()
	}
	if err = errors.Join(err, f.Close()); err != nil {
		return err
	}
	return os.Rename(f.Name(), filepath.Join(dir.Name(), name))
}

func tryRunnerLock(dir *os.File, name string) (*os.File, error) {
	path := filepath.Join(dir.Name(), name)
	info, err := os.Lstat(path)
	if err == nil && !info.Mode().IsRegular() {
		return nil, errors.New("invalid sandbox config lock")
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	return filelock.Try(path)
}

func removeStateEntry(dir *os.File, name string) error {
	return os.RemoveAll(filepath.Join(dir.Name(), name))
}

func removeStateFile(dir *os.File, name string) error {
	err := os.Remove(filepath.Join(dir.Name(), name))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

func syncLink(path string) (string, error) {
	parent, err := safepath.Open(filepath.Dir(path), true)
	if err != nil {
		return "", err
	}
	defer parent.Close()
	return os.Readlink(path)
}

func newBackTemp(parent *os.File, name string, mode os.FileMode) (*os.File, error) {
	return os.OpenFile(filepath.Join(parent.Name(), name), os.O_CREATE|os.O_EXCL|os.O_WRONLY, mode)
}
func installBackTemp(parent *os.File, tmp, base string, existing bool) error {
	src, dst := filepath.Join(parent.Name(), tmp), filepath.Join(parent.Name(), base)
	if existing {
		return os.Rename(src, dst)
	}
	return os.Link(src, dst)
}
