package safepath

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
)

// CheckLoginFile checks the profile directory and existing session file without creating either.
func CheckLoginFile(path string) error {
	for dir := filepath.Dir(path); ; dir = filepath.Dir(dir) {
		f, err := Open(dir, true)
		if errors.Is(err, os.ErrNotExist) && dir != filepath.Dir(dir) {
			continue
		}
		if err != nil {
			return err
		}
		info, err := f.Stat()
		f.Close()
		if err != nil {
			return err
		}
		if runtime.GOOS != "windows" && info.Mode().Perm()&0300 != 0300 {
			return errors.New("profile directory requires owner write and search permissions")
		}
		break
	}
	f, err := OpenSessionFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return err
	}
	if info.Mode().Perm()&0200 == 0 {
		return errors.New("session file is read-only")
	}
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0600 {
		return errors.New("session file requires permissions 0600")
	}
	return nil
}
