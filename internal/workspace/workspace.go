package workspace

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"gx/internal/filelock"
	"gx/internal/model"
)

type Workspace struct {
	Root     string
	authPath string
}

func Open(root, authPath string) (*Workspace, error) {
	path, err := filepath.Abs(root)
	if err != nil {
		return nil, err
	}
	path, err = filepath.EvalSymlinks(path)
	if err != nil {
		return nil, err
	}
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("%s is not a directory", path)
	}
	authPath, err = filepath.Abs(authPath)
	if err != nil {
		return nil, err
	}
	return &Workspace{Root: path, authPath: authPath}, nil
}

// resolve canonicalizes the existing ancestor of a proposed new file as well.
func (w *Workspace) resolve(raw string) (string, error) {
	path := filepath.FromSlash(raw)
	if path == "~" || strings.HasPrefix(path, "~"+string(filepath.Separator)) {
		home, err := os.UserHomeDir()
		if err != nil || !filepath.IsAbs(home) {
			return "", errors.New("cannot expand ~ without an absolute home directory")
		}
		path = home + strings.TrimPrefix(path, "~")
	}
	base := w.Root
	volume := filepath.VolumeName(path)
	if filepath.IsAbs(path) {
		base = volume + string(filepath.Separator)
		path = strings.TrimPrefix(path, volume)
	} else if volume != "" {
		return "", fmt.Errorf("drive-relative path is ambiguous: %s", path)
	}
	// Resolve each symlink before interpreting a subsequent "..". Cleaning
	// first could turn an external target into an apparently local one.
	for _, part := range strings.Split(path, string(filepath.Separator)) {
		switch part {
		case "", ".":
			continue
		case "..":
			base = filepath.Dir(base)
			continue
		}
		base = filepath.Join(base, part)
		info, err := os.Lstat(base)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return "", err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			base, err = filepath.EvalSymlinks(base)
			if err != nil {
				return "", err
			}
		}
	}
	return base, nil
}
func (w *Workspace) relative(path string) (string, bool) {
	rel, err := filepath.Rel(w.Root, path)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return path, false
	}
	return filepath.ToSlash(rel), true
}

const maxFileBytes = 4 << 20

func (w *Workspace) readText(path string) (string, error) {
	info, err := os.Stat(path)
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("%s is not a regular file", path)
	}
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	credential, err := w.credential()
	if err != nil {
		return "", err
	}
	opened, err := f.Stat()
	if err != nil {
		return "", err
	}
	if credential.matches(path, opened) {
		return "", errPrivateFile
	}
	b, err := io.ReadAll(io.LimitReader(f, maxFileBytes+1))
	if err != nil {
		return "", err
	}
	if len(b) > maxFileBytes {
		return "", fmt.Errorf("%s exceeds the %d-byte text file limit", path, maxFileBytes)
	}
	s := string(b)
	if !utf8.ValidString(s) || strings.IndexByte(s, 0) >= 0 {
		return "", fmt.Errorf("%s contains binary data", path)
	}
	return s, nil
}

// Instructions returns the root and nested AGENTS.md files in precedence order.
func (w *Workspace) Instructions(path string) (string, error) {
	target, err := w.resolve(path)
	if err != nil {
		return "", err
	}
	if _, in := w.relative(target); !in {
		return "", nil
	}
	info, err := os.Stat(target)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	if info == nil || !info.IsDir() {
		target = filepath.Dir(target)
	}
	relative, inside := w.relative(target)
	if !inside {
		return "", fmt.Errorf("workspace root is unavailable: %s", w.Root)
	}
	dirs := []string{w.Root}
	if relative != "." {
		for _, part := range strings.Split(relative, "/") {
			dirs = append(dirs, filepath.Join(dirs[len(dirs)-1], part))
		}
	}
	var out strings.Builder
	for _, dir := range dirs {
		file := filepath.Join(dir, "AGENTS.md")
		_, err := os.Lstat(file)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return "", err
		}
		resolved, err := w.resolve(file)
		if err != nil {
			return "", err
		}
		if _, in := w.relative(resolved); !in {
			return "", fmt.Errorf("instruction file resolves outside workspace: %s", file)
		}
		s, err := w.readText(resolved)
		if err != nil {
			return "", err
		}
		rel, _ := w.relative(file)
		fmt.Fprintf(&out, "\n[%s]\n%s\n", rel, s)
	}
	return strings.TrimSpace(out.String()), nil
}

type Action struct {
	Call         model.Call
	Edit         *model.Edit
	Instructions string
	Routine      bool
	// Target is the canonical path or shell working directory shown to the reviewer.
	Target    string
	workspace *Workspace
	rawPath   string
	args      map[string]string
	direct    []string
}

func (w *Workspace) Prepare(ctx context.Context, call model.Call) (*Action, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	args, err := arguments(call)
	if err != nil {
		return nil, err
	}
	raw := args["path"]
	if call.Name == "shell" {
		raw = args["cwd"]
	}
	target, err := w.resolve(raw)
	if err != nil {
		return nil, err
	}
	if call.Name != "shell" {
		if err := w.checkFile(target); err != nil {
			return nil, err
		}
	}
	ins, err := w.Instructions(target)
	if err != nil {
		return nil, err
	}
	a := &Action{Call: call, Target: target, workspace: w, rawPath: raw, args: args, Instructions: ins}
	rel, inside := w.relative(target)
	switch call.Name {
	case "shell":
		info, err := os.Stat(target)
		if err != nil {
			return nil, err
		}
		if !info.IsDir() {
			return nil, fmt.Errorf("shell cwd must be a directory: %s", target)
		}
		a.direct = directCommand(args["command"], target)
		if len(a.direct) > 0 && a.direct[0] == "/usr/bin/git" && !simpleGit(ctx, target) {
			a.direct = nil
		}
		a.Routine = inside && len(a.direct) > 0
	case "write_file", "edit_file":
		before, err := w.readText(target)
		created := errors.Is(err, os.ErrNotExist)
		if err != nil && !(created && call.Name == "write_file") {
			return nil, err
		}
		after := args["content"]
		if call.Name == "edit_file" {
			old := args["old_string"]
			if strings.Count(before, old) != 1 {
				return nil, errors.New("old_string must match exactly once; read the current file and retry")
			}
			after = strings.Replace(before, old, args["new_string"], 1)
		}
		if len(after) > maxFileBytes || strings.IndexByte(after, 0) >= 0 {
			return nil, errors.New("result must fit the text file limit and contain no NUL bytes")
		}
		a.Edit = &model.Edit{Path: rel, Before: before, After: after, Created: created}
		a.Routine = (inside || created) && !sensitive(target)
	default:
		a.Routine = true
	}
	return a, nil
}

func sensitive(path string) bool {
	path = "/" + strings.ToLower(filepath.ToSlash(path)) + "/"
	for _, part := range []string{".git/hooks", ".git/config", ".git/config.worktree", ".ssh/authorized_keys", ".ssh/config", "library/launchagents", "library/launchdaemons", ".config/autostart", ".config/fish/config.fish", ".zshrc", ".bashrc", ".bash_profile", ".profile"} {
		if strings.Contains(path, "/"+part+"/") {
			return true
		}
	}
	return false
}

func (a *Action) checkTarget() error {
	target, err := a.workspace.resolve(a.rawPath)
	if err != nil {
		return err
	}
	if a.Call.Name != "shell" {
		if err := a.workspace.checkFile(target); err != nil {
			return err
		}
	}
	if target != a.Target {
		return errors.New("target changed after preview; request a new action")
	}
	return nil
}
func (a *Action) Execute(ctx context.Context) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if err := a.checkTarget(); err != nil {
		return "", err
	}
	switch a.Call.Name {
	case "write_file", "edit_file":
		if err := a.apply(ctx); err != nil {
			return "", err
		}
		return "edited " + a.Edit.Path, nil
	case "read_file":
		return a.workspace.readText(a.Target)
	case "search", "list_files":
		return a.discover(ctx)
	case "shell":
		return a.run(ctx)
	}
	return "", fmt.Errorf("unknown tool %q", a.Call.Name)
}

// ErrEditDurability means the change was published, but gx could not confirm
// that its directory entry would survive a crash.
var ErrEditDurability = errors.New("edit published but durability is uncertain")

func (a *Action) apply(ctx context.Context) error {
	lock, err := lockEdit(ctx, a.Target)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err := a.checkTarget(); err != nil {
		return err
	}
	dir := filepath.Dir(a.Target)
	if err := ensureEditDir(dir); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".gx-edit-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	defer tmp.Close()
	if _, err := tmp.WriteString(a.Edit.After); err != nil {
		return err
	}
	if !a.Edit.Created {
		info, err := os.Stat(a.Target)
		if err != nil {
			return err
		}
		if err := tmp.Chmod(info.Mode().Perm()); err != nil {
			return err
		}
	}
	if err := tmp.Sync(); err != nil {
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := a.checkTarget(); err != nil {
		return err
	}
	if !a.Edit.Created {
		before, err := a.workspace.readText(a.Target)
		if err != nil {
			return err
		}
		if before != a.Edit.Before {
			return errors.New("file changed after preview; read it and request a new edit")
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if a.Edit.Created {
		// A hard link publishes the complete file only if the destination remains absent.
		if err := os.Link(tmp.Name(), a.Target); err != nil {
			return err
		}
		if err := os.Remove(tmp.Name()); err != nil {
			return fmt.Errorf("%w: %v", ErrEditDurability, err)
		}
	} else if err := os.Rename(tmp.Name(), a.Target); err != nil {
		return err
	}
	if err := filelock.SyncDir(dir); err != nil {
		return fmt.Errorf("%w: %v", ErrEditDurability, err)
	}
	return nil
}

// A new directory must itself be reachable after a crash before its contents
// can be considered durable.
func ensureEditDir(path string) error {
	info, err := os.Stat(path)
	if err == nil {
		if !info.IsDir() {
			return fmt.Errorf("%s is not a directory", path)
		}
		return nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	parent := filepath.Dir(path)
	if err := ensureEditDir(parent); err != nil {
		return err
	}
	if err := os.Mkdir(path, 0755); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	return filelock.SyncDir(parent)
}
