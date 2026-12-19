package workspace

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"gx/internal/model"
	"gx/internal/safepath"
)

// ProvenPushBranch supplies evidence for review only. Never run Git or
// evaluate shell expressions to establish the current branch.
func (a *Action) ProvenPushBranch() string {
	if a.shell.Action != "run" || !filepath.IsAbs(a.Target) {
		return ""
	}
	branch := directPushBranch(a.shell.Command)
	if branch == "" || len(branch) > 255 || !utf8.ValidString(branch) || model.SafeCallText(branch, 255) != branch {
		return ""
	}
	for cwd := a.Target; ; cwd = filepath.Dir(cwd) {
		dir := filepath.Join(cwd, ".git")
		info, err := os.Lstat(dir)
		if os.IsNotExist(err) && filepath.Dir(cwd) != cwd {
			continue
		}
		if err != nil {
			return ""
		}
		// An invalid nearest marker never inherits an outer repository's HEAD.
		if !info.IsDir() {
			if !info.Mode().IsRegular() {
				return ""
			}
			target, ok := strings.CutPrefix(branchMetadata(dir), "gitdir:")
			target = strings.Trim(target, " \t\r\n")
			if !ok || target == "" {
				return ""
			}
			dir = gitLocation(cwd, target)
		}
		if branchMetadata(filepath.Join(dir, "HEAD")) == "ref: refs/heads/"+branch {
			return branch
		}
		return ""
	}
}

func branchMetadata(path string) string {
	f, err := safepath.Open(path, false)
	if err != nil {
		return ""
	}
	defer f.Close()
	const limit = 4096
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil || len(data) > limit {
		return ""
	}
	return strings.Trim(string(data), " \t\r\n")
}

// Unlike routine command detection, a push must have no redirections,
// including a trailing 2>&1. Only literal shell words can establish a match.
func directPushBranch(command string) string {
	if strings.ContainsAny(command, "\n\r\x00") {
		return ""
	}
	words := literalWords(command, true)
	if len(words) < 4 || words[0] != "git" || words[1] != "push" {
		return ""
	}
	last := words[len(words)-1]
	if last == "HEAD" || strings.HasPrefix(last, "-") {
		return ""
	}
	return last
}
