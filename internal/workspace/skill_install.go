package workspace

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"unicode"
	"unicode/utf8"

	"gx/internal/filelock"

	"gx/internal/safepath"
)

func validSkillDirectoryName(name string) bool {
	return name != "." && filepath.IsLocal(name) && !strings.ContainsAny(name, "/\\") &&
		len(name) <= 256 && utf8.ValidString(name) && strings.IndexFunc(name, unicode.IsControl) < 0
}

func (w *Workspace) localSkillSource(source string) (string, error) {
	if strings.TrimSpace(source) == "" {
		return "", errors.New("install_skill requires a local source directory")
	}
	path, err := w.resolve(source)
	if err != nil {
		return "", err
	}
	info, err := os.Stat(path)
	if err != nil {
		return "", err
	}
	if !info.IsDir() {
		return "", fmt.Errorf("%s is not a skill source directory", source)
	}
	return path, nil
}

// InstallLocalSkills publishes one complete directory at a time. Transaction
// files live outside the catalog so discovery cannot observe a partial copy.
func (w *Workspace) InstallLocalSkills(ctx context.Context, source, filter string) (string, error) {
	src, err := w.localSkillSource(source)
	if err != nil {
		return "", err
	}
	return w.installSkillPack(ctx, src, source, filter)
}

func (w *Workspace) installSkillPack(ctx context.Context, src, source, filter string) (string, error) {
	profile := filepath.Dir(w.authPath)
	store := filepath.Join(profile, "skills")
	var names []string
	err := filepath.WalkDir(src, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if d.IsDir() && (path == profile || path == store || strings.HasPrefix(d.Name(), ".git")) {
			return fs.SkipDir
		}
		if d.Name() != "SKILL.md" || !d.Type().IsRegular() {
			return nil
		}
		dir := filepath.Dir(path)
		base := filepath.Base(dir)
		if !validSkillDirectoryName(base) || dir != src && strings.HasPrefix(base, ".") {
			return nil
		}
		name, _, _, id, _ := w.skillMetadata(path, base)
		if name == "" || filter != "" && filter != name && filter != base {
			return nil
		}
		if err := w.installDirectory(ctx, dir, store, base, name, id); err != nil {
			return err
		}
		names = append(names, name)
		return nil
	})
	if err != nil {
		return "", err
	}
	if len(names) == 0 {
		return fmt.Sprintf("No matching skills were installed into gx from %q.", source), nil
	}
	return fmt.Sprintf("Installed %d skill(s) into gx.\n- %s\n", len(names), strings.Join(names, "\n- ")), nil
}

func (w *Workspace) installDirectory(ctx context.Context, src, store, base, name string, expected os.FileInfo) error {
	transactions := filepath.Join(filepath.Dir(store), ".skill-transactions")
	for _, target := range []string{store, transactions} {
		if rel, err := filepath.Rel(src, target); err == nil && (rel == "." || filepath.IsLocal(rel)) {
			return errors.New("managed skill storage is inside the selected skill")
		}
	}
	if err := ensureSkillDirectories(filepath.Dir(store), store, transactions); err != nil {
		return err
	}
	dest := filepath.Join(store, base)
	lock, err := filelock.ForPath(ctx, dest)
	if err != nil {
		return err
	}
	defer lock.Close()
	transaction := filepath.Join(transactions, base)
	backup := filepath.Join(transaction, "previous")
	stage := filepath.Join(transaction, "staged")
	// An interrupted replacement may have moved the old directory aside.
	// Recover it before discarding unfinished staging data on retry.
	if info, err := os.Lstat(transaction); err == nil {
		if !info.IsDir() {
			return errors.New("invalid skill transaction directory")
		}
		if _, err := os.Lstat(dest); errors.Is(err, os.ErrNotExist) {
			if err := os.Rename(backup, dest); err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
		} else if err != nil {
			return err
		}
		if err := os.RemoveAll(transaction); err != nil {
			return err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := os.Mkdir(transaction, 0700); err != nil {
		return err
	}
	cleanup := true
	defer func() {
		if cleanup {
			os.RemoveAll(transaction)
		}
	}()
	err = filepath.WalkDir(src, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if strings.HasPrefix(d.Name(), ".git") {
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		dest := filepath.Join(stage, rel)
		switch {
		case d.IsDir():
			return os.Mkdir(dest, 0700)
		case d.Type().IsRegular():
			return w.copySkillAsset(ctx, path, dest)
		}
		return nil
	})
	if err != nil {
		return err
	}
	current, err := os.Lstat(filepath.Join(src, "SKILL.md"))
	stagedName, _, _, _, _ := w.skillMetadata(filepath.Join(stage, "SKILL.md"), base)
	if err != nil || !os.SameFile(expected, current) || expected.Size() != current.Size() || !expected.ModTime().Equal(current.ModTime()) || stagedName != name {
		return errors.New("skill metadata changed during installation")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	err = os.Rename(dest, backup)
	previous := err == nil
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := os.Rename(stage, dest); err != nil {
		if previous {
			if restoreErr := os.Rename(backup, dest); restoreErr != nil {
				cleanup = false
				return fmt.Errorf("install failed (%v); previous skill retained at %s: %w", err, backup, restoreErr)
			}
		}
		return err
	}
	return filelock.SyncDir(store)
}

func (w *Workspace) copySkillAsset(ctx context.Context, path, dest string) error {
	f, err := safepath.Open(path, false)
	if err != nil {
		return err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return err
	}
	credential, err := w.credential()
	if err != nil {
		return err
	}
	if credential.matches(path, info) {
		return errPrivateFile
	}
	if !info.Mode().IsRegular() {
		return errors.New("skill asset is not a regular file")
	}
	out, err := os.OpenFile(dest, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600|info.Mode().Perm()&0100)
	if err != nil {
		return err
	}
	// Check for cancellation between chunks, including for large binary assets.
	for err == nil && ctx.Err() == nil {
		_, err = io.CopyN(out, f, 256<<10)
	}
	if err == io.EOF {
		err = nil
	}
	if err == nil && ctx.Err() == nil {
		after, statErr := f.Stat()
		if statErr != nil {
			err = statErr
		} else if after.Size() != info.Size() || !after.ModTime().Equal(info.ModTime()) {
			err = errors.New("skill asset changed during installation")
		} else {
			err = out.Sync()
		}
	}
	return errors.Join(err, ctx.Err(), out.Close())
}

func ensureSkillDirectories(dirs ...string) error {
	for _, dir := range dirs {
		if err := os.MkdirAll(dir, 0700); err != nil {
			return err
		}
		current, err := filepath.EvalSymlinks(dir)
		if err != nil || current != dir {
			return errors.New("managed skill storage must be an ordinary directory")
		}
	}
	return nil
}

func (w *Workspace) ManagedSkillsDir() string {
	return filepath.Join(filepath.Dir(w.authPath), "skills")
}

func (w *Workspace) CreateManagedSkill(ctx context.Context, name string) (string, error) {
	if !validSkillDirectoryName(name) {
		return "", errors.New("invalid skill name: use a single directory name")
	}
	store := w.ManagedSkillsDir()
	dir := filepath.Join(store, name)
	lock, err := filelock.ForPath(ctx, dir)
	if err != nil {
		return "", err
	}
	defer lock.Close()
	if err := ensureSkillDirectories(filepath.Dir(store), store, dir); err != nil {
		return "", err
	}
	path := filepath.Join(dir, "SKILL.md")
	// Replace only the primary document. Existing supporting files survive.
	f, err := os.CreateTemp(dir, ".template-*")
	if err != nil {
		return "", err
	}
	defer os.Remove(f.Name())
	_, err = fmt.Fprintf(f, "---\nname: %s\ndescription: Describe when this skill should activate\n---\n\n# %s\n\nInstructions for this skill...\n", name, name)
	if err = errors.Join(err, f.Sync(), f.Close()); err != nil {
		return "", err
	}
	if err := os.Rename(f.Name(), path); err != nil {
		return "", err
	}
	return path, filelock.SyncDir(dir)
}

func (w *Workspace) RemoveManagedSkill(ctx context.Context, name string) error {
	for _, skill := range w.SkillCatalog() {
		if skill.Name != name {
			continue
		}
		dir := skill.candidate
		logical := filepath.FromSlash(skill.Path)
		if !filepath.IsAbs(logical) {
			logical = filepath.Join(w.Root, logical)
		}
		if filepath.Dir(dir) != w.ManagedSkillsDir() || logical != filepath.Join(dir, "SKILL.md") {
			return fmt.Errorf("skill %q is managed at %s; remove it there", name, skill.Path)
		}
		lock, err := filelock.ForPath(ctx, dir)
		if err != nil {
			return err
		}
		defer lock.Close()
		file := filepath.Join(dir, "SKILL.md")
		current, err := filepath.EvalSymlinks(file)
		if err != nil || current != file {
			return errors.New("skill location changed")
		}
		info, err := os.Lstat(file)
		if err != nil || !os.SameFile(info, skill.identity) {
			return errors.New("selected skill changed")
		}
		if err := os.RemoveAll(dir); err != nil {
			return err
		}
		return filelock.SyncDir(filepath.Dir(dir))
	}
	return fmt.Errorf("skill %q not found", name)
}
