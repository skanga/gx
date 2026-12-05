package workspace

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"

	"gx/internal/filelock"
	"gx/internal/model"
)

// stageFileEdit returns a closed, synced file in the destination directory.
func stageFileEdit(dir, content string, previous os.FileInfo) (string, error) {
	f, err := os.CreateTemp(dir, ".gx-edit-*")
	if err != nil {
		return "", err
	}
	_, err = f.WriteString(content)
	if err == nil && previous != nil {
		err = f.Chmod(previous.Mode().Perm())
	}
	if err == nil {
		err = f.Sync()
	}
	err = errors.Join(err, f.Close())
	if err != nil {
		os.Remove(f.Name())
		return "", err
	}
	return f.Name(), nil
}

// UndoEdit reverses a tracked write at its originally resolved path.
func (w *Workspace) UndoEdit(ctx context.Context, target string, edit model.Edit) error {
	if !filepath.IsAbs(target) {
		return errors.New("undo requires an absolute target")
	}
	lock, err := filelock.ForPath(ctx, target)
	if err != nil {
		return err
	}
	defer lock.Close()
	a := Action{workspace: w, Target: target, rawPath: target}
	if err := a.checkTarget(); err != nil {
		return err
	}
	info, err := os.Lstat(target)
	missing := errors.Is(err, os.ErrNotExist)
	if err != nil && !missing {
		return err
	}
	if !missing && !info.Mode().IsRegular() {
		return errors.New("undo target is not a regular file")
	}
	dir := filepath.Dir(target)
	if edit.Created {
		if missing {
			return nil
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := syscall.Unlink(target); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	} else {
		tmp, err := stageFileEdit(dir, edit.Before, info)
		if err != nil {
			return err
		}
		defer os.Remove(tmp)
		if err := a.checkTarget(); err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := os.Rename(tmp, target); err != nil {
			return err
		}
	}
	if err := filelock.SyncDir(dir); err != nil {
		return fmt.Errorf("%w: %v", ErrEditDurability, err)
	}
	return nil
}
