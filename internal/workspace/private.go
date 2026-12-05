package workspace

import (
	"errors"
	"gx/internal/gateway"
	"os"
	"path/filepath"
	"strings"
)

// File tools also reject aliases of credentials.
var errPrivateFile = errors.New("gx's private credential file is unavailable to file tools")

type privateFile []credentialFile

type credentialFile struct {
	path string
	info os.FileInfo
}

func (w *Workspace) credential() (privateFile, error) {
	var c privateFile
	for _, raw := range []string{w.authPath, filepath.Join(filepath.Dir(w.authPath), gateway.KeyFile), filepath.Join(filepath.Dir(w.authPath), gateway.LoginFile), filepath.Join(filepath.Dir(w.authPath), gateway.RevocationsFile)} {
		target, err := w.resolve(raw)
		if err != nil {
			return nil, err
		}
		info, err := os.Stat(target)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
		c = append(c, credentialFile{target, info})
	}
	return c, nil
}
func (c privateFile) matches(path string, info os.FileInfo) bool {
	for _, file := range c {
		rel, err := filepath.Rel(file.path, path)
		if err == nil && rel == "." || info != nil && file.info != nil && os.SameFile(info, file.info) {
			return true
		}
		if dir, err := filepath.Rel(filepath.Dir(file.path), filepath.Dir(path)); err == nil && dir == "." && strings.HasPrefix(filepath.Base(path), ".gx-api-key-") {
			return true
		}
	}
	return false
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
