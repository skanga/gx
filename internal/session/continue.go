package session

import (
	"errors"
	"os"
	"path/filepath"

	"gx/internal/filelock"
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

// HasInterruptedTurn checks the session selected by -c without claiming a
// retry, converting a journal, or creating a new session.
func HasInterruptedTurn(root, repo string) bool {
	id, err := RememberedSession(root, repo)
	if err != nil {
		return false
	}
	f, err := openSnapshot(root, repo, id)
	if err == nil {
		defer f.Close()
		held, err := filelock.Held(filepath.Join(filepath.Dir(f.Name()), id+".lock"))
		if err != nil || held {
			return false
		}
		state, err := readStoredSnapshot(f, id)
		return err == nil && state.SuspendedSystem != nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return false
	}
	base, err := sessionCatalogDir(root)
	if err != nil {
		return false
	}
	v2 := filepath.Join(base, "v2")
	dir := filepath.Join(v2, id)
	if checkStoreDirectory(v2) != nil || checkStoreDirectory(dir) != nil {
		return false
	}
	lock, err := openSnapshotFile(filepath.Join(dir, "lock"))
	if err != nil {
		return false
	}
	defer lock.Close()
	if filelock.TryShared(lock) != nil {
		return false
	}
	var unfinished bool
	_, isRoot, err := readFXJournal(filepath.Join(dir, "log.jsonl"), id, func(r fxRecord) error {
		switch r.Kind {
		case "turn_started":
			unfinished = true
		case "turn_committed":
			unfinished = false
		case "turn_interrupted":
			unfinished = r.Reason == "crash" || r.Reason == "closed"
		}
		return nil
	})
	return err == nil && isRoot && unfinished
}
