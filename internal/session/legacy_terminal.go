package session

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"

	"gx/internal/filelock"
	"gx/internal/safepath"
)

// Stage the hosted terminal files before publishing the session snapshot.
// The archive uses the same per-session terminal directory as fx conversion.
func (s *Session) importLegacyTerminal(sessionDir string, family *legacyFamilyImport) error {
	// macOS temporary directories and WSL profile parents may have aliases.
	// Open every component inside the profile without following links.
	profile := filepath.Dir(filepath.Dir(sessionDir))
	abs, err := filepath.Abs(profile)
	if err != nil {
		return err
	}
	parent, err := filepath.EvalSymlinks(filepath.Dir(abs))
	if err != nil {
		return err
	}
	source := filepath.Join(parent, filepath.Base(abs), "sessions", s.id, "terminal")
	from, err := safepath.Open(source, true)
	if err != nil {
		family.omit(s.id, "terminal", "unreadable", "it can't be read")
		// fx leaves an unreadable terminal directory in the v1 session.
		return nil
	}
	defer from.Close()
	owner := s.canonicalProfile
	for _, part := range []string{"terminal", s.id} {
		owner = filepath.Join(owner, part)
		if _, err := ensureFilesDir(owner); err != nil {
			return err
		}
		dir, err := safepath.Open(owner, true)
		if err != nil {
			return err
		}
		// fx makes older profile terminal folders private as it opens them.
		if runtime.GOOS != "windows" {
			err = dir.Chmod(0700)
		}
		if err := errors.Join(err, dir.Close()); err != nil {
			return err
		}
	}
	// The native session lease serializes imports and lets a retry discard
	// the staging directory left by an interrupted copy.
	stage := filepath.Join(owner, ".gx-terminal-import")
	if err := os.RemoveAll(stage); err != nil {
		return err
	}
	if err := os.Mkdir(stage, 0700); err != nil {
		return err
	}
	defer os.RemoveAll(stage)
	if err := copySessionTree(from, stage, "terminal", 0, family, s.id, false); err != nil {
		return err
	}
	target := filepath.Join(owner, "terminal")
	// The parent writer lease is held. The imported snapshot is published
	// only after this rename and its directory sync.
	if err := os.RemoveAll(target); err != nil {
		return err
	}
	if err := os.Rename(stage, target); err != nil {
		return err
	}
	return filelock.SyncDir(owner)
}

func copySessionTree(source *os.File, target, relative string, depth int, family *legacyFamilyImport, id string, bestEffort bool) error {
	// Keep entries returned before a source directory read error, as fx does.
	entries, readErr := source.ReadDir(-1)
	if readErr != nil {
		family.omit(id, relative, "unreadable", "it can't be read")
	}
	for _, entry := range entries {
		name := entry.Name()
		path := filepath.Join(source.Name(), name)
		dest := filepath.Join(target, name)
		rel := relative + "/" + name
		switch {
		case entry.IsDir():
			if depth+1 >= 8 {
				family.omit(id, rel, "too_deep", "it is nested deeper than the copy goes")
				continue
			}
			var child *os.File
			var err error
			if bestEffort {
				child, err = openRecoveryDirectory(path)
			} else {
				child, err = safepath.Open(path, true)
			}
			if err != nil {
				family.omit(id, rel, "unreadable", "it can't be read")
				continue
			}
			_, err = ensureFilesDir(dest)
			if err == nil {
				err = copySessionTree(child, dest, rel, depth+1, family, id, bestEffort)
			}
			child.Close()
			if err != nil && bestEffort {
				family.omit(id, rel, "unreadable", "it could not be copied")
				continue
			}
			if err != nil {
				return err
			}
		case entry.Type().IsRegular():
			file, err := safepath.Open(path, false)
			if err != nil {
				family.omit(id, rel, "unreadable", "it can't be read")
				continue
			}
			err = copyLegacyTerminalFile(file, dest)
			file.Close()
			if err != nil && bestEffort {
				family.omit(id, rel, "unreadable", "it could not be copied")
				continue
			}
			if err != nil {
				return err
			}
		default:
			family.omit(id, rel, "not_regular", "it is not a file or folder")
		}
	}
	return filelock.SyncDir(target)
}

func copyLegacyTerminalFile(source *os.File, target string) error {
	file, err := os.OpenFile(target, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	_, err = io.Copy(file, source)
	if err == nil {
		err = file.Sync()
	}
	return errors.Join(err, file.Close())
}
