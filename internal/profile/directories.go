package profile

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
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
		if !validDirectoryPath(path) || !filepath.IsAbs(path) || slices.Contains(paths[:i], path) {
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
	paths, err := directoryPaths(layers[1].Directories)
	for _, source := range paths {
		if _, e := resolveSavedDirectory(primary, source); e != nil {
			return nil, ErrInvalidDirectories
		}
	}
	return paths, err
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

type directoryIdentity struct {
	path   string
	pinned bool
}

func validDirectoryPath(path string) bool {
	return len(path) > 0 && len(path) <= 4096 && utf8.ValidString(path) && !strings.ContainsRune(path, 0)
}

func resolveSavedDirectory(primary, source string) (directoryIdentity, error) {
	if !validDirectoryPath(source) || !filepath.IsAbs(source) {
		return directoryIdentity{}, &DirectoryError{"InvalidPath", "path is invalid"}
	}
	current := source
	for {
		real, err := filepath.EvalSymlinks(current)
		if err == nil {
			info, err := os.Stat(real)
			if err != nil || (current != source && !info.IsDir()) {
				break
			}
			if current == source {
				if real == primary {
					return directoryIdentity{}, &DirectoryError{"PrimaryDirectory", "the primary workspace cannot be added or removed"}
				}
				return directoryIdentity{real, info.IsDir()}, nil
			}
			suffix, err := filepath.Rel(current, filepath.Clean(source))
			if err != nil {
				break
			}
			return directoryIdentity{filepath.Join(real, suffix), false}, nil
		}
		if !errors.Is(err, os.ErrNotExist) {
			break
		}
		parent := filepath.Dir(current)
		if parent == current {
			break
		}
		current = parent
	}
	return directoryIdentity{}, &DirectoryError{"InvalidPath", "path is invalid"}
}

// DirectoryLaunch holds workspace options for one process. Saved entries still
// count toward the limit when suppressed or temporarily unavailable.
type DirectoryLaunch struct {
	Added         []string
	SuppressSaved bool
	primary       string
	observed      map[string]directoryIdentity
	sources       []string
}

// Canonical resolves launch operands once so a changed symlink cannot redirect access.
func (opts DirectoryLaunch) Canonical(primary string) (DirectoryLaunch, error) {
	var paths []string
	for _, operand := range opts.Added {
		path, err := directoryPath(primary, operand)
		if err != nil {
			return DirectoryLaunch{}, err
		}
		if !slices.Contains(paths, path) {
			paths = append(paths, path)
		}
	}
	opts.primary = primary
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
func (opts *DirectoryLaunch) Rows(saved []string) ([]DirectoryRow, error) {
	observed := make(map[string]directoryIdentity, len(saved))
	var identities []string
	for _, source := range saved {
		id := opts.observed[source]
		if !id.pinned {
			var err error
			id, err = resolveSavedDirectory(opts.primary, source)
			if err != nil {
				return nil, err
			}
		}
		observed[source] = id
		if !slices.Contains(identities, id.path) {
			identities = append(identities, id.path)
		}
	}
	all := slices.Clone(identities)
	for _, path := range opts.Added {
		if !slices.Contains(all, path) {
			all = append(all, path)
		}
	}
	if len(all) > DirectoryLimit {
		return nil, &DirectoryError{"TooManyDirectories", "additional directory limit reached"}
	}
	rows := make([]DirectoryRow, 0, len(all))
	for _, path := range all {
		supplied := slices.Contains(opts.Added, path)
		available := DirectoryAvailable(path)
		rows = append(rows, DirectoryRow{path, slices.Contains(identities, path), supplied, available, available && (supplied || !opts.SuppressSaved)})
	}
	opts.sources = slices.Clone(saved)
	opts.observed = observed
	return rows, nil
}

func directoryPath(primary, operand string) (string, error) {
	if !validDirectoryPath(operand) {
		return "", &DirectoryError{"InvalidPath", "path is invalid"}
	}
	path := operand
	if !filepath.IsAbs(path) {
		path = filepath.Join(primary, path)
	}
	real, err := filepath.EvalSymlinks(path)
	if err != nil {
		if errors.Is(err, syscall.ENOTDIR) {
			return "", &DirectoryError{"NotDirectory", "path is not a directory"}
		}
		return "", &DirectoryError{"PathNotFound", "directory does not exist"}
	}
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
	return real, nil
}

func ChangeDirectories(storage, primary, action, operand string) (paths []string, changed bool, err error) {
	launch := DirectoryLaunch{primary: primary}
	saved, err := SavedDirectories(storage, primary)
	if err != nil && !errors.Is(err, ErrInvalidDirectories) {
		return nil, false, err
	}
	if _, err := launch.Rows(saved); err != nil {
		return nil, false, err
	}
	return launch.Change(storage, primary, action, operand)
}

func (opts *DirectoryLaunch) removalPath(primary, operand string) (string, error) {
	normalized := filepath.Clean(operand)
	if !filepath.IsAbs(normalized) {
		normalized = filepath.Join(primary, normalized)
	}
	for _, source := range opts.sources {
		if filepath.Clean(source) == normalized {
			return opts.observed[source].path, nil
		}
	}
	id, err := resolveSavedDirectory(primary, operand)
	if err != nil {
		return "", err
	}
	for _, saved := range opts.observed {
		if saved.path == id.path {
			return id.path, nil
		}
	}
	if slices.Contains(opts.Added, id.path) {
		return id.path, nil
	}
	return "", &DirectoryError{"UnknownAdditionalDirectory", "directory is not configured as an additional workspace"}
}

// DirectoryChangeError distinguishes invalid input from a failed settings
// write and from a successful write whose resulting access cannot be loaded.
type DirectoryChangeError struct {
	Phase DirectoryChangePhase
	Err   error
}

type DirectoryChangePhase int

const (
	DirectoryStage DirectoryChangePhase = iota
	DirectoryCommit
	DirectoryReload
)

func (e *DirectoryChangeError) Error() string { return e.Err.Error() }
func (e *DirectoryChangeError) Unwrap() error { return e.Err }

// DirectoryReconciliation reports which saved roots were visible after a
// replacement whose durability could not be confirmed.
type DirectoryReconciliation int

const (
	DirectoryUnconfirmed DirectoryReconciliation = iota
	DirectoryIntended
	DirectoryPrevious
)

func (r DirectoryReconciliation) Error() string {
	const prefix = "settings durability is uncertain; reloaded settings match "
	switch r {
	case DirectoryIntended:
		return prefix + "the requested update"
	case DirectoryPrevious:
		return prefix + "the previous state, so the update was not applied"
	default:
		return prefix + "neither the requested nor previous state"
	}
}

// Compare against the user's observed roots, not the merged write. A concurrent
// writer's additions must not become live access on an uncertain commit.
func (opts DirectoryLaunch) reconcile(storage, primary, action, path string) ([]string, error) {
	durable, err := SavedDirectories(storage, primary)
	if errors.Is(err, ErrInvalidDirectories) {
		return nil, DirectoryUnconfirmed
	}
	if err != nil {
		return nil, err
	}
	fresh := DirectoryLaunch{primary: primary}
	rows, err := fresh.Rows(durable)
	if err != nil {
		return nil, err
	}
	var actual, previous []string
	for _, row := range rows {
		actual = append(actual, row.Path)
	}
	for _, source := range opts.sources {
		id := opts.observed[source].path
		if !slices.Contains(previous, id) {
			previous = append(previous, id)
		}
	}
	intended := slices.Clone(previous)
	switch action {
	case "add":
		if !slices.Contains(intended, path) {
			intended = append(intended, path)
		}
	case "remove":
		intended = slices.DeleteFunc(intended, func(p string) bool { return p == path })
	case "clear":
		intended = nil
	}
	switch {
	case slices.Equal(actual, intended):
		return intended, DirectoryIntended
	case slices.Equal(actual, previous):
		return nil, DirectoryPrevious
	default:
		return nil, DirectoryUnconfirmed
	}
}

func (opts *DirectoryLaunch) Change(storage, primary, action, operand string) (paths []string, changed bool, err error) {
	phase := DirectoryStage
	defer func() {
		if err != nil {
			err = &DirectoryChangeError{phase, err}
		}
	}()
	var path string
	next := *opts
	next.primary = primary
	if action == "add" {
		path, err = directoryPath(primary, operand)
		if err != nil {
			return nil, false, err
		}
	}
	if action == "remove" {
		path, err = opts.removalPath(primary, operand)
		if err != nil {
			return nil, false, err
		}
		if i := slices.Index(next.Added, path); i >= 0 {
			next.Added = slices.Delete(slices.Clone(next.Added), i, i+1)
		}
	}
	if action == "clear" {
		next.Added = nil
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
		original := paths
		if action == "remove" {
			saved := false
			for _, id := range opts.observed {
				if id.path == path {
					saved = true
					break
				}
			}
			if !saved {
				return false, nil
			}
		}
		paths = nil
		observed := make(map[string]directoryIdentity)
		found := false
		for _, source := range original {
			id, known := next.observed[source]
			dest := source
			if known {
				dest = id.path
			}
			if dest == path {
				found = true
				if action == "remove" {
					continue
				}
			}
			if known && dest != source && slices.Contains(original, dest) {
				if _, seen := next.observed[dest]; !seen {
					continue
				}
			}
			if !slices.Contains(paths, dest) {
				paths = append(paths, dest)
			}
			if known {
				observed[dest] = id
			}
		}
		switch action {
		case "add":
			count := slices.Clone(paths)
			for _, added := range next.Added {
				if !slices.Contains(count, added) {
					count = append(count, added)
				}
			}
			if !slices.Contains(count, path) {
				count = append(count, path)
			}
			if len(count) > DirectoryLimit {
				return false, &DirectoryError{"TooManyDirectories", "additional directory limit reached"}
			}
			if !found {
				paths = append(paths, path)
				observed[path] = directoryIdentity{path, true}
			}
		case "remove": // Matching sources were omitted above.
		case "clear":
			paths = nil
		default:
			return false, errors.New("unknown workspace action")
		}
		next.observed = observed
		if slices.Equal(paths, original) && action != "clear" {
			return false, nil
		}
		if _, exists := node["additional_directories"]; !exists && len(paths) == 0 {
			return false, nil
		}
		if len(paths) == 0 {
			delete(node, "additional_directories")
		} else {
			node["additional_directories"] = paths
		}
		return true, nil
	}
	phase = DirectoryCommit
	var reloadErr error
	changed, err = editSettings(storage, []string{"workspaces", primary}, true, func(node map[string]any) (bool, error) {
		dirty, err := update(node)
		if err != nil {
			return false, err
		}
		// Validate the combined limit under the settings lock, before either state changes.
		if _, err = next.Rows(paths); err != nil {
			var e *DirectoryError
			if errors.As(err, &e) && e.Code != "TooManyDirectories" {
				// fx commits the durable patch before reporting an invalid
				// saved source discovered while reloading the workspace.
				reloadErr = &DirectoryError{"InvalidSettingsFormat", "workspace update failed"}
				return dirty, nil
			}
			return false, err
		}
		return dirty, nil
	})
	var syncErr *directorySyncError
	if errors.As(err, &syncErr) {
		phase = DirectoryReload
		paths, err = opts.reconcile(storage, primary, action, path)
		if err == DirectoryIntended {
			// Pin the confirmed canonical identities before making them active.
			next.observed = make(map[string]directoryIdentity, len(paths))
			for _, p := range paths {
				next.observed[p] = directoryIdentity{p, true}
			}
			if _, e := next.Rows(paths); e != nil {
				return nil, false, e
			}
			*opts = next
		}
		return paths, false, err
	}
	if err == nil {
		phase = DirectoryReload
		err = reloadErr
	}
	if err == nil {
		*opts = next
	}
	return
}
