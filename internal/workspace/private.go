package workspace

import (
	"errors"
	"os"
	"path/filepath"
)

// Check the one credential path selected by the CLI, including a symlink in
// any of its parent directories and other hard links to the credential inode.
var errPrivateFile = errors.New("gx's private credential file is unavailable to file tools")

type privateFile struct {
	path string
	info os.FileInfo
}

func (w *Workspace) credential() (privateFile, error) {
	var c privateFile
	target, err := w.resolve(w.authPath)
	if err != nil {
		return c, err
	}
	info, err := os.Stat(target)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return c, err
	}
	return privateFile{path: target, info: info}, nil
}
func (c privateFile) matches(path string, info os.FileInfo) bool {
	rel, err := filepath.Rel(c.path, path)
	return (err == nil && rel == ".") || (info != nil && c.info != nil && os.SameFile(info, c.info))
}
func (w *Workspace) checkFile(path string) error {
	credential, err := w.credential()
	if err != nil {
		return err
	}
	info, err := os.Stat(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if credential.matches(path, info) {
		return errPrivateFile
	}
	return nil
}
