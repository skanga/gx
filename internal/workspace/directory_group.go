package workspace

import (
	"errors"
	"sync"
	"sync/atomic"

	"gx/internal/profile"
)

// DirectoryGroup shares one launch's directory grants across terminal instances.
// Only an idle instance installs a new snapshot. Workers keep their current roots.
type DirectoryGroup struct {
	mu      sync.Mutex
	current atomic.Pointer[directorySnapshot]
}

type directorySnapshot struct {
	primary, storage string
	launch           profile.DirectoryLaunch
	saved            []string
	rows             []profile.DirectoryRow
}

func (g *DirectoryGroup) attach(w *Workspace, storage string, launch profile.DirectoryLaunch) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	if s := g.current.Load(); s != nil {
		if s.primary != w.Root || s.storage != storage {
			return errors.New("workspace group belongs to a different launch directory or profile")
		}
		w.directoryGroup = g
		w.SyncDirectories()
		return nil
	}
	dirs, err := profile.SavedDirectories(storage, w.Root)
	if errors.Is(err, profile.ErrInvalidDirectories) {
		w.SettingsWarnings = append(w.SettingsWarnings, err.Error())
	} else if err != nil {
		return err
	}
	w.DirectoryLaunch, err = launch.Canonical(w.Root)
	if err != nil {
		return err
	}
	w.SavedDirectories = dirs
	if _, err = w.RefreshDirectories(); err != nil {
		return err
	}
	w.directoryGroup = g
	w.publishDirectories(storage)
	return nil
}

func (w *Workspace) publishDirectories(storage string) {
	s := &directorySnapshot{w.Root, storage, w.DirectoryLaunch, w.SavedDirectories, w.DirectoryRows}
	w.directoryVersion = s
	w.directoryGroup.current.Store(s)
}

func (w *Workspace) SyncDirectories() {
	if w.directoryGroup == nil {
		return
	}
	s := w.directoryGroup.current.Load()
	if w.directoryVersion == s {
		return
	}
	w.DirectoryLaunch, w.SavedDirectories = s.launch, s.saved
	w.InstallDirectoryRows(s.rows)
	w.directoryVersion = s
}

// ChangeDirectories serializes runtime-only changes as well as durable edits.
func (w *Workspace) ChangeDirectories(storage, action, path string) (changed, restore bool, err error) {
	if g := w.directoryGroup; g != nil {
		g.mu.Lock()
		defer g.mu.Unlock()
		w.SyncDirectories()
	}
	launch := w.DirectoryLaunch
	paths, changed, err := launch.Change(storage, w.LaunchDirectory, action, path)
	if err != nil && !errors.Is(err, profile.DirectoryIntended) {
		return false, false, err
	}
	rows, loadErr := launch.Rows(paths)
	if loadErr != nil {
		return false, false, &profile.DirectoryChangeError{Phase: profile.DirectoryReload, Err: loadErr}
	}
	restore = len(w.DirectoryLaunch.Added) > len(launch.Added)
	w.DirectoryLaunch, w.SavedDirectories = launch, paths
	w.InstallDirectoryRows(rows)
	if w.directoryGroup != nil {
		w.publishDirectories(storage)
	}
	return changed, restore, err
}
