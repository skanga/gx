package profile

import (
	"encoding/json"
	"errors"

	"os"
	"path/filepath"
	"slices"
	"syscall"
)

const DirectoryLimit = 16

var ErrInvalidDirectories = errors.New("additional_directories must be an array of at most 16 unique absolute directory paths for the current primary workspace")

type DirectoryError struct{ Code, Message string }

func (e *DirectoryError) Error() string { return e.Message }

func directoryPaths(raw json.RawMessage) ([]string, error) {
	if raw == nil {
		return nil, nil
	}
	var paths []string
	if err := json.Unmarshal(raw, &paths); err != nil || paths == nil || len(paths) > DirectoryLimit {
		return nil, ErrInvalidDirectories
	}
	for i, path := range paths {
		if !ValidAuthority(path) || filepath.Clean(path) != path || slices.Contains(paths[:i], path) {
			return nil, ErrInvalidDirectories
		}
	}
	return paths, nil
}
func SavedDirectories(storage, primary string) ([]string, error) {
	layers, err := readSettingsLayers(storage, primary)
	if err != nil || len(layers) == 0 {
		return nil, err
	}
	return directoryPaths(layers[1].Directories)
}

// A saved canonical path can disappear. A link subsequently installed there
// must not give a different directory the original workspace's permissions.
func DirectoryAvailable(path string) bool {
	real, err := filepath.EvalSymlinks(path)
	if err != nil || real != path {
		return false
	}
	info, err := os.Stat(real)
	return err == nil && info.IsDir()
}

func ChangeDirectories(storage, primary, action, operand string) (paths []string, changed bool, err error) {
	path := operand
	if action != "clear" {
		if !filepath.IsAbs(path) {
			path = primary + string(filepath.Separator) + path
		}
		real, e := filepath.EvalSymlinks(path)
		switch {
		case e == nil:
			path = real
			info, e := os.Stat(real)
			if e != nil {
				return nil, false, e
			}
			if !info.IsDir() && action == "add" {
				return nil, false, &DirectoryError{"NotDirectory", "path is not a directory"}
			}
		case errors.Is(e, os.ErrNotExist), errors.Is(e, syscall.ENOTDIR):
			if action == "add" {
				if errors.Is(e, syscall.ENOTDIR) {
					return nil, false, &DirectoryError{"NotDirectory", "path is not a directory"}
				}
				return nil, false, &DirectoryError{"PathNotFound", "directory does not exist"}
			}
			path = filepath.Clean(path)
		default:
			return nil, false, e
		}
		if path == primary && action == "add" {
			return nil, false, &DirectoryError{"PrimaryDirectory", "the primary workspace cannot be added or removed"}
		}
	}
	changed, err = editSettings(storage, []string{"workspaces", primary}, true, func(node map[string]any) (bool, error) {
		if value, ok := node["additional_directories"]; ok {
			raw, e := json.Marshal(value)
			if e != nil {
				return false, e
			}
			paths, e = directoryPaths(raw)
			if errors.Is(e, ErrInvalidDirectories) {
				switch action {
				case "clear":
					delete(node, "additional_directories")
					return true, nil
				case "remove":
					return false, &DirectoryError{"InvalidPath", "path is invalid"}
				default:
					return false, &DirectoryError{"InvalidSettingsFormat", "workspace update failed"}
				}
			}
			if e != nil {
				return false, e
			}
		}
		i := slices.Index(paths, path)
		switch action {
		case "add":
			if i >= 0 {
				return false, nil
			}
			if len(paths) >= DirectoryLimit {
				return false, &DirectoryError{"TooManyDirectories", "additional directory limit reached"}
			}
			paths = append(paths, path)
		case "remove":
			if i < 0 {
				return false, &DirectoryError{"InvalidPath", "path is invalid"}
			}
			paths = slices.Delete(paths, i, i+1)
		case "clear":
			if _, ok := node["additional_directories"]; !ok {
				return false, nil
			}
			paths = nil
		default:
			return false, errors.New("unknown workspace action")
		}
		if len(paths) == 0 {
			delete(node, "additional_directories")
		} else {
			node["additional_directories"] = paths
		}
		return true, nil
	})
	return
}
