package capture

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"gx/internal/safepath"
)

var (
	errNotGit      = errors.New("not_git")
	errPrivateRoot = errors.New("private_root")
	errForeignDir  = errors.New("foreign_git_dir")
)

type repository struct {
	workTree, gitDir, commonDir     string
	autocrlf, eol, attributesFile   string
	ignoredAttributes               []string
	lineEndingsOnly                 bool
	ignoreFileMode, emulateSymlinks bool
	profilePath                     string // Git-relative path of a profile inside the worktree.
}

type gitOutput struct{ data bytes.Buffer }

func (o *gitOutput) Write(p []byte) (int, error) {
	if len(p) > (64<<20)-o.data.Len() {
		return 0, errors.New("capture git output exceeds 64 MiB")
	}
	return o.data.Write(p)
}

// Run read-only plumbing with no ambient index or worktree overrides. Local
// ignore and repository format settings still apply. No filesystem monitor
// or lazy network fetch should run merely to measure the repository.
func gitCmd(ctx context.Context, dir string, args ...string) *exec.Cmd {
	flags := []string{"--no-pager", "--no-optional-locks", "-c", "core.fsmonitor=false", "-c", "core.hooksPath=" + os.DevNull, "-c", "core.untrackedCache=false"}
	cmd := exec.CommandContext(ctx, "git", append(flags, args...)...)
	cmd.Dir = dir
	env := slices.DeleteFunc(cmd.Environ(), func(e string) bool { return strings.HasPrefix(strings.ToUpper(e), "GIT_") })
	cmd.Env = append(env, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_TERMINAL_PROMPT=0", "GIT_NO_LAZY_FETCH=1", "GIT_ALLOW_PROTOCOL=")
	return cmd
}

func git(ctx context.Context, dir string, args ...string) ([]byte, error) {
	cmd := gitCmd(ctx, dir, args...)
	var output gitOutput
	cmd.Stdout = &output
	if err := cmd.Run(); err != nil {
		return nil, err
	}
	return output.data.Bytes(), nil
}

// Read only Git's Boolean index and file-mode settings. --get-regexp emits
// the canonical Boolean after the key and returns exit status 1 for no match.
func (r *repository) readIndexSettings(ctx context.Context) error {
	data, err := gitConfigOutput(ctx, r.workTree, "--bool", "--get-regexp", `^(index\.sparse|core\.(filemode|symlinks))$`)
	if err != nil {
		return err
	}
	var sparse bool
	for _, line := range strings.Split(string(data), "\n") {
		key, value, _ := strings.Cut(line, " ")
		switch key {
		case "index.sparse":
			sparse = value == "true"
		case "core.filemode":
			r.ignoreFileMode = value == "false"
		case "core.symlinks":
			r.emulateSymlinks = value == "false"
		}
	}
	if sparse {
		return errSparseIndex
	}
	return nil
}

func gitPath(ctx context.Context, dir, flag string) (string, error) {
	out, err := git(ctx, dir, "rev-parse", "--path-format=absolute", flag)
	if err != nil {
		return "", err
	}
	// Git terminates its answer with one LF. Other whitespace is filename data.
	return canonicalGitPath(strings.TrimSuffix(string(out), "\n"))
}

func canonicalGitPath(raw string) (string, error) {
	path := filepath.FromSlash(raw)
	if !filepath.IsAbs(path) {
		return "", errForeignDir
	}
	return filepath.EvalSymlinks(path)
}

// A single rev-parse avoids two Git startups per discovery. Its path output
// uses LF separators; ask individually for paths that themselves contain LF.
func repositoryPaths(ctx context.Context, dir string) (repository, error) {
	flags := []string{"--show-toplevel", "--git-dir", "--git-common-dir"}
	data, err := git(ctx, dir, append([]string{"rev-parse", "--path-format=absolute"}, flags...)...)
	if err != nil {
		return repository{}, errNotGit
	}
	lines := strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
	var r repository
	for i, dst := range []*string{&r.workTree, &r.gitDir, &r.commonDir} {
		if len(lines) == len(flags) {
			*dst, err = canonicalGitPath(lines[i])
		} else {
			*dst, err = gitPath(ctx, dir, flags[i])
		}
		if err != nil {
			return repository{}, err
		}
	}
	return r, nil
}

func relativeInside(root, path string) (string, bool) {
	rel, err := filepath.Rel(root, path)
	return filepath.ToSlash(rel), err == nil && (rel == "." || filepath.IsLocal(rel))
}

func discover(ctx context.Context, folder, profile string) (repository, error) {
	path, err := filepath.Abs(folder)
	if err != nil {
		return repository{}, err
	}
	path, err = filepath.EvalSymlinks(path)
	if err != nil {
		return repository{}, err
	}
	repo, err := repositoryPaths(ctx, path)
	root := repo.workTree
	if ctx.Err() != nil {
		return repository{}, ctx.Err()
	}
	if err != nil {
		return repository{}, err
	}
	if _, inside := relativeInside(root, path); !inside {
		return repository{}, errForeignDir
	}
	if filepath.Dir(root) == root {
		return repository{}, errPrivateRoot
	}
	if home, err := os.UserHomeDir(); err == nil {
		if home, err = filepath.EvalSymlinks(home); err == nil {
			if _, inside := relativeInside(root, home); inside {
				return repository{}, errPrivateRoot
			}
		}
	}
	if profile != "" {
		if p, err := filepath.EvalSymlinks(profile); err == nil {
			if _, inside := relativeInside(p, root); inside {
				return repository{}, errPrivateRoot
			}
			if rel, inside := relativeInside(root, p); inside {
				repo.profilePath = rel
			}
		} else if !os.IsNotExist(err) {
			return repository{}, err
		}
	}
	dot := filepath.Join(root, ".git")
	stat, err := os.Lstat(dot)
	if err != nil {
		return repository{}, err
	}
	switch {
	case stat.IsDir():
		if dot != repo.gitDir {
			return repository{}, errForeignDir
		}
	case !stat.Mode().IsRegular():
		return repository{}, errForeignDir
	case repo.gitDir != repo.commonDir:
		f, err := safepath.Open(filepath.Join(repo.gitDir, "gitdir"), false)
		if err != nil {
			return repository{}, errForeignDir
		}
		defer f.Close()
		data, err := io.ReadAll(io.LimitReader(f, 65537))
		if err != nil || len(data) > 65536 {
			return repository{}, errForeignDir
		}
		target := strings.TrimRight(string(data), "\r\n")
		if !filepath.IsAbs(target) {
			target = filepath.Join(repo.gitDir, target)
		}
		if real, err := filepath.EvalSymlinks(target); err != nil || real != dot {
			return repository{}, errForeignDir
		}
	case filepath.Base(repo.gitDir) == ".git" && repo.gitDir != dot:
		return repository{}, errForeignDir
	}
	return repo, nil
}

// WorkTree resolves a mutation's directory, including a directory the
// mutation is about to create. An ineligible repository has no capture root.
func WorkTree(ctx context.Context, dir, profile string) string {
	if !filepath.IsAbs(dir) {
		return ""
	}
	for {
		_, err := os.Stat(dir)
		if err == nil {
			break
		}
		if !errors.Is(err, os.ErrNotExist) {
			return ""
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return ""
		}
		dir = parent
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	r, err := discover(ctx, dir, profile)
	if err != nil {
		return ""
	}
	return r.workTree
}
