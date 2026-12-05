package profile

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"syscall"
	"unicode/utf8"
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

// DirectoryLaunch holds workspace options for one process. Saved entries still
// count toward the limit when suppressed or temporarily unavailable.
type DirectoryLaunch struct {
	Added         []string
	SuppressSaved bool
}

// Canonical resolves launch operands once so a changed symlink cannot redirect access.
func (opts DirectoryLaunch) Canonical(primary string) (DirectoryLaunch, error) {
	var paths []string
	for _, operand := range opts.Added {
		path, err := directoryPath(primary, operand, false)
		if err != nil {
			return DirectoryLaunch{}, err
		}
		if !slices.Contains(paths, path) {
			paths = append(paths, path)
		}
	}
	opts.Added = paths
	return opts, nil
}

type DirectoryRow struct {
	Path        string `json:"path"`
	Saved       bool   `json:"saved"`
	CommandLine bool   `json:"command_line"`
	Available   bool   `json:"available"`
	Active      bool   `json:"active"`
}

// Rows combines canonical launch operands with the saved settings in display order.
func (opts DirectoryLaunch) Rows(saved []string) ([]DirectoryRow, error) {
	rows := make([]DirectoryRow, 0, len(saved))
	all := slices.Clone(saved)
	for _, path := range opts.Added {
		if !slices.Contains(all, path) {
			all = append(all, path)
		}
	}
	if len(all) > DirectoryLimit {
		return nil, &DirectoryError{"TooManyDirectories", "additional directory limit reached"}
	}
	for _, path := range all {
		supplied := slices.Contains(opts.Added, path)
		available := DirectoryAvailable(path)
		rows = append(rows, DirectoryRow{path, slices.Contains(saved, path), supplied, available, available && (supplied || !opts.SuppressSaved)})
	}
	return rows, nil
}

func directoryPath(primary, operand string, removing bool) (string, error) {
	if operand == "" || !utf8.ValidString(operand) {
		return "", &DirectoryError{"InvalidPath", "path is invalid"}
	}
	path := operand
	if !filepath.IsAbs(path) {
		path = filepath.Join(primary, path)
	}
	real, err := filepath.EvalSymlinks(path)
	if err != nil {
		if removing && (errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ENOTDIR)) {
			return filepath.Clean(path), nil
		}
		if errors.Is(err, syscall.ENOTDIR) {
			return "", &DirectoryError{"NotDirectory", "path is not a directory"}
		}
		return "", &DirectoryError{"PathNotFound", "directory does not exist"}
	}
	if !removing {
		if real == primary {
			return "", &DirectoryError{"PrimaryDirectory", "the primary workspace cannot be added or removed"}
		}
		info, err := os.Stat(real)
		if err != nil {
			return "", err
		}
		if !info.IsDir() {
			return "", &DirectoryError{"NotDirectory", "path is not a directory"}
		}
	}
	return real, nil
}

func ChangeDirectories(storage, primary, action, operand string) (paths []string, changed bool, err error) {
	return (&DirectoryLaunch{}).Change(storage, primary, action, operand)
}

func (opts *DirectoryLaunch) Change(storage, primary, action, operand string) (paths []string, changed bool, err error) {
	var path string
	if action != "clear" {
		path, err = directoryPath(primary, operand, action == "remove")
		if err != nil {
			return nil, false, err
		}
	}
	next := *opts
	if action == "clear" {
		next.Added = nil
	} else if action == "remove" {
		if i := slices.Index(opts.Added, path); i >= 0 {
			next.Added = slices.Delete(slices.Clone(opts.Added), i, i+1)
		}
	}
	update := func(node map[string]any) (bool, error) {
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
			paths = append(paths, path)
		case "remove":
			if i < 0 && slices.Contains(opts.Added, path) {
				return false, nil
			}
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
	}
	changed, err = editSettings(storage, []string{"workspaces", primary}, true, func(node map[string]any) (bool, error) {
		dirty, err := update(node)
		if err != nil {
			return false, err
		}
		// Validate the combined limit under the settings lock, before either state changes.
		if _, err = next.Rows(paths); err != nil {
			return false, err
		}
		return dirty, nil
	})
	if err == nil {
		*opts = next
	}
	return
}
