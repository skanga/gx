package session

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"unicode"
)

type InvalidSessionFolder struct{ Path string }

func (e *InvalidSessionFolder) Error() string {
	path := e.Path
	if strings.IndexFunc(path, unicode.IsControl) >= 0 {
		path = strconv.QuoteToGraphic(path)
	}
	return path + " is not a session folder in this profile"
}

// IDFromFolder resolves filesystem aliases before checking the owning profile.
func IDFromFolder(root, path string) (string, error) {
	profile, err := profileDir(root)
	if err != nil {
		return "", err
	}
	folder, err := filepath.EvalSymlinks(path)
	if err != nil || !validID(filepath.Base(folder)) {
		return "", &InvalidSessionFolder{path}
	}
	owner, err := os.Stat(filepath.Dir(folder))
	if err != nil {
		return "", &InvalidSessionFolder{path}
	}
	parents := []string{filepath.Join(profile, "session-files")}
	base, err := sessionCatalogDir(root)
	if err != nil {
		return "", err
	}
	parents = append(parents, filepath.Join(base, "v2"))
	found := false
	for _, candidate := range parents {
		parent, err := os.Lstat(candidate)
		if err == nil && parent.IsDir() && os.SameFile(parent, owner) {
			found = true
			break
		}
	}
	if !found {
		return "", &InvalidSessionFolder{path}
	}
	entry, err := os.Stat(folder)
	if err != nil || !entry.IsDir() {
		return "", &InvalidSessionFolder{path}
	}
	return filepath.Base(folder), nil
}

// ResumeFolder returns the canonical folder only if it resolves back to this
// session inside the profile. An unavailable folder falls back to an ID report.
func ResumeFolder(root, id string) string {
	if !validID(id) {
		return ""
	}
	path, err := filepath.Abs(filepath.Join(root, "session-files", id))
	if err != nil {
		return ""
	}
	path, err = filepath.EvalSymlinks(path)
	if err != nil {
		return ""
	}
	resolved, err := IDFromFolder(root, path)
	if err != nil || resolved != id {
		return ""
	}
	return path
}

func ensureFilesDir(dir string) (string, error) {
	if err := ensureDir(dir); err != nil {
		return "", err
	}
	info, err := os.Lstat(dir)
	if err != nil {
		return "", err
	}
	if !info.IsDir() {
		return "", ErrUnsafeRecoveryPath
	}
	return dir, nil
}

func (s *Session) filesDir(id string) (string, error) {
	root := filepath.Dir(filepath.Dir(filepath.Dir(s.path)))
	return sessionFilesDir(root, id)
}

func sessionFilesDir(root, id string) (string, error) {
	if !validID(id) {
		return "", ErrUnsafeRecoveryPath
	}
	dir, err := filepath.Abs(root)
	if err != nil {
		return "", err
	}
	parent, err := ensureFilesDir(filepath.Join(dir, "session-files"))
	if err != nil {
		return "", err
	}
	return ensureFilesDir(filepath.Join(parent, id))
}
