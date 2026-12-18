package session

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"unicode"
)

// LegacyWriteError identifies v1 input that another user could modify.
type LegacyWriteError struct {
	dir, entry string
	child      bool
}

func (e *LegacyWriteError) Unwrap() error { return ErrUnsafeRecoveryPath }

func (e *LegacyWriteError) Error() string {
	id := filepath.Base(e.dir)
	prefix := ""
	if e.child {
		prefix = "its subagent " + id + ": "
	}
	object := "its folder"
	if e.entry != "" {
		name := e.entry
		if len(name) > 160 || strings.IndexFunc(name, func(r rune) bool { return !unicode.IsPrint(r) }) >= 0 {
			name = "something"
		}
		object = name + " in its folder"
	}
	path := "'" + strings.ReplaceAll(e.dir, "'", "'\\''") + "'"
	if home := os.Getenv("GX_HOME"); home != "" {
		if root, err := filepath.Abs(home); err == nil && filepath.Join(root, "sessions", id) == e.dir {
			path = `"$GX_HOME"/sessions/` + id
		}
	}
	if strings.IndexFunc(path, func(r rune) bool { return !unicode.IsPrint(r) }) >= 0 {
		return prefix + "others can write " + object + "; remove group and other write permissions from this session folder"
	}
	return fmt.Sprintf("%sothers can write %s, so its files may not be the ones gx saved; make it private with `chmod -R go-w %s`", prefix, object, path)
}

// V1 has no integrity seal on its family records. Check the member and
// its immediate subagent metadata before opening a lock or reading a turn.
// Deeper result files are verified separately against their saved digests.
func checkLegacyAccess(dir string, child bool) error {
	info, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return ErrUnsafeRecoveryPath
	}
	if runtime.GOOS == "windows" {
		return nil
	}
	if info.Mode().Perm()&0022 != 0 {
		return &LegacyWriteError{dir, "", child}
	}
	for _, sub := range []string{"", "subagent"} {
		folder := filepath.Join(dir, sub)
		if sub != "" {
			entry, err := os.Lstat(folder)
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			if err != nil {
				return err
			}
			if !entry.IsDir() {
				return ErrUnsafeRecoveryPath
			}
		}
		entries, err := os.ReadDir(folder)
		if err != nil {
			return err
		}
		for _, entry := range entries {
			stat, err := entry.Info()
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			if err != nil {
				return err
			}
			if (stat.IsDir() || stat.Mode().IsRegular()) && stat.Mode().Perm()&0022 != 0 {
				return &LegacyWriteError{dir, filepath.ToSlash(filepath.Join(sub, entry.Name())), child}
			}
		}
	}
	return nil
}
