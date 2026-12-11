package filetree

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"gx/internal/safepath"
)

// SandboxExcludes returns the two ignore sources that are not carried by
// .gitignore files in a workspace upload. Git resolves scope and worktree
// layout. Only user-owned settings may select an arbitrary external file.
func SandboxExcludes(ctx context.Context, root string, listed func(string) bool) (string, bool) {
	defaultPath := ""
	if xdg := os.Getenv("XDG_CONFIG_HOME"); filepath.IsAbs(xdg) {
		defaultPath = filepath.Join(xdg, "git", "ignore")
	} else if home, err := os.UserHomeDir(); err == nil {
		defaultPath = filepath.Join(home, ".config", "git", "ignore")
	}
	global := defaultPath
	userPath := true
	raw, err := indexGit(ctx, root, nil, "config", "--null", "--show-scope", "--type=path", "--get", "core.excludesFile")
	if err != nil {
		var status *exec.ExitError
		if !errors.As(err, &status) || status.ExitCode() != 1 {
			return "", false
		}
	} else {
		scope, path, ok := strings.Cut(strings.TrimSuffix(string(raw), "\x00"), "\x00")
		if !ok {
			return "", false
		}
		global = path
		userPath = scope == "global" || scope == "system" || scope == "command"
		if path != "" {
			if !filepath.IsAbs(path) {
				global = filepath.Join(root, path)
				userPath = false
			}
			if !userPath {
				rel, err := filepath.Rel(root, global)
				if err != nil || !filepath.IsLocal(rel) || !listed(filepath.ToSlash(rel)) {
					return "", false
				}
			}
		}
	}
	info, err := indexGit(ctx, root, nil, "rev-parse", "--git-path", "info/exclude")
	if err != nil {
		return "", false
	}
	infoPath := strings.TrimSuffix(string(info), "\n")
	if !filepath.IsAbs(infoPath) {
		infoPath = filepath.Join(root, infoPath)
	}
	var text strings.Builder
	for i, p := range []string{global, infoPath} {
		if p == "" {
			continue
		}
		if i == 0 && userPath {
			p, err = filepath.EvalSymlinks(p)
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			if err != nil {
				return "", false
			}
		}
		f, err := safepath.Open(p, false)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return "", false
		}
		b, err := io.ReadAll(io.LimitReader(f, (1<<20)+1))
		f.Close()
		if err != nil || len(b) > 1<<20 {
			return "", false
		}
		text.Write(b)
		if len(b) > 0 && b[len(b)-1] != '\n' {
			text.WriteByte('\n')
		}
	}
	return text.String(), true
}
