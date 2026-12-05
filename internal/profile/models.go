package profile

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"gx/internal/filelock"
)

const ModelsFile = "model-preferences.json"

func modelPreferences(root string) (map[string]string, error) {
	path := filepath.Join(root, ModelsFile)
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return map[string]string{}, nil
	}
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() > 1<<20 {
		return nil, fmt.Errorf("invalid model preferences in %s", path)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var ids map[string]string
	if err := json.Unmarshal(data, &ids); err != nil || ids == nil {
		return nil, fmt.Errorf("invalid model preferences in %s", path)
	}
	return ids, nil
}

func Model(root, connection string) (string, error) {
	ids, err := modelPreferences(root)
	return ids[connection], err
}

func SaveModel(root, connection, id string) error {
	return saveModelChoice(root, connection, id, "")
}

// SelectProvider stores the active protocol and its selected model together.
func SelectProvider(root, protocol, connection, id string) error {
	return saveModelChoice(root, connection, id, protocol)
}

func SelectedProvider(root string) (string, error) {
	ids, err := modelPreferences(root)
	if err != nil {
		return "", err
	}
	return ids["provider"], nil
}

func saveModelChoice(root, connection, id, protocol string) error {
	if err := os.MkdirAll(root, 0700); err != nil {
		return err
	}
	lock, err := filelock.Try(filepath.Join(root, ModelsFile+".lock"))
	if err != nil {
		return err
	}
	defer lock.Close()
	ids, err := modelPreferences(root)
	if err != nil || (ids[connection] == id && (protocol == "" || ids["provider"] == protocol)) {
		return err
	}
	ids[connection] = id
	if protocol != "" {
		ids["provider"] = protocol
	}
	data, err := json.Marshal(ids)
	if err != nil {
		return err
	}
	if len(data) > 1<<20 {
		return errors.New("model preferences exceed the size limit")
	}
	return replaceFile(filepath.Join(root, ModelsFile), data)
}
