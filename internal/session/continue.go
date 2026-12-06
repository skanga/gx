package session

import (
	"errors"
	"os"
	"path/filepath"
)

// Older profiles recorded only the most recently worked session ID in each
// workspace. Its modification time is the available timestamp for that turn.
func legacyContinuation(root, workspace string) (string, int64, error) {
	path := filepath.Join(root, "continue", repositoryKey(workspace))
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return "", 0, nil
	}
	invalid := errors.New("the remembered session ID could not be read; choose one with gx -r or gx --resume <id>")
	if err != nil || !info.Mode().IsRegular() || (info.Size() != 32 && info.Size() != 13) {
		return "", 0, invalid
	}
	data, err := os.ReadFile(path)
	if len(data) == 13 && data[12] == '\n' {
		data = data[:12]
	}
	if err != nil || !validID(string(data)) {
		return "", 0, invalid
	}
	return string(data), info.ModTime().UnixNano(), nil
}

// RememberedSession finds the most recent interactive work among sessions
// currently assigned to the workspace. A read-only resume carries that work
// timestamp with the session without giving it a newer timestamp.
func RememberedSession(root, repo string) (string, error) {
	dir, workspace, err := location(root, repo)
	if err != nil {
		return "", err
	}
	legacy, legacyTime, err := legacyContinuation(filepath.Dir(filepath.Dir(dir)), workspace)
	if err != nil {
		return "", err
	}
	page, err := readCatalog(root, workspace, false, 0, "")
	if err != nil {
		return "", err
	}
	var id string
	var latest int64
	for _, row := range page.Sessions {
		worked := row.interactiveAt
		if row.ID == legacy {
			worked = max(worked, legacyTime)
		}
		if worked > latest {
			latest, id = worked, row.ID
		}
	}
	if id == "" {
		return "", errors.New("no remembered session for this workspace; choose one with gx -r or gx --resume <id>")
	}
	return id, nil
}
