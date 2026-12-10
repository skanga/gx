package filelock

import (
	"errors"
	"os"
)

// The JavaScript host filesystem has no advisory file locking API.
func Try(string) (*os.File, error)   { return nil, errors.ErrUnsupported }
func Held(string) (bool, error)      { return false, errors.ErrUnsupported }
func TryShared(*os.File) error       { return errors.ErrUnsupported }
func lockDirectory() (string, error) { return "", errors.ErrUnsupported }
func SyncDir(path string) error {
	dir, err := os.Open(path)
	if err != nil {
		return err
	}
	defer dir.Close()
	return dir.Sync()
}
