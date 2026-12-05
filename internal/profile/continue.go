package profile

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

func continuationPath(root, workspace string) string {
	return filepath.Join(root, "continue", fmt.Sprintf("%x", sha256.Sum256([]byte(workspace))))
}

// RememberSession is called when an interactive worker takes a turn, including
// recovery. Loading a transcript, choosing it in a picker, and one-shot asks
// leave the user's continuation target alone.
func RememberSession(root, workspace, id string) error {
	path := continuationPath(root, workspace)
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	return replaceFile(path, []byte(id))
}

func RememberedSession(root, workspace string) (string, error) {
	path := continuationPath(root, workspace)
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return "", errors.New("no remembered session for this workspace; choose one with gx -r or gx --resume <id>")
	}
	invalid := errors.New("the remembered session ID could not be read; choose one with gx -r or gx --resume <id>")
	if err != nil || !info.Mode().IsRegular() || info.Size() != 32 {
		return "", invalid
	}
	data, err := os.ReadFile(path)
	if err != nil || len(data) != 32 {
		return "", invalid
	}
	if _, err := hex.DecodeString(string(data)); err != nil {
		return "", invalid
	}
	return string(data), nil
}
