package filelock

import (
	"os"
	"path/filepath"
)

func lockDirectory() (string, error) {
	cache, err := os.UserCacheDir()
	if err != nil {
		return "", err
	}
	dir := filepath.Join(cache, "gx", "edit-locks")
	return dir, os.MkdirAll(dir, 0700)
}
