package profile

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"gx/internal/filelock"
)

func replaceFile(path string, b []byte) error {
	dir := filepath.Dir(path)
	f, err := os.CreateTemp(dir, ".saving-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err = f.Write(b); err == nil {
		err = f.Sync()
	}
	if err = errors.Join(err, f.Close()); err != nil {
		return err
	}
	if err = os.Rename(f.Name(), path); err != nil {
		return err
	}
	return filelock.SyncDir(dir)
}

func historyPath(root, repo string) string {
	return filepath.Join(root, "history", fmt.Sprintf("%x.json", sha256.Sum256([]byte(repo))))
}

func RecentPrompts(root, repo string) ([]string, error) {
	path := historyPath(root, repo)
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() > 1<<20 {
		return nil, errors.New("invalid prompt history file")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var rows []string
	err = json.Unmarshal(raw, &rows)
	return rows, err
}

func RememberPrompt(root, repo, line string) error {
	if line == "" || len(line) > 256<<10 {
		return nil
	}
	path := historyPath(root, repo)
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	lock, err := filelock.Try(path + ".lock")
	if err != nil {
		return err
	}
	defer lock.Close()
	rows, err := RecentPrompts(root, repo)
	if err != nil {
		return err
	}
	if len(rows) > 0 && rows[len(rows)-1] == line {
		return nil
	}
	// Budget the serialized representation including JSON quoting.
	rows = append(rows, line)
	start := len(rows)
	bytes := 2
	for start > 0 && len(rows)-start < 100 {
		entry, err := json.Marshal(rows[start-1])
		if err != nil {
			return err
		}
		if len(entry) > 256<<10 || bytes+len(entry)+1 > 1<<20 {
			break
		}
		bytes += len(entry) + 1
		start--
	}
	if start == len(rows) {
		return nil
	}
	data, err := json.Marshal(rows[start:])
	if err != nil {
		return err
	}
	return replaceFile(path, data)
}
