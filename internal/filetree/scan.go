package filetree

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

type scanFolder struct {
	rel   string
	rules []ignoreRule
}

type Report struct {
	RootError  error
	Repository bool
	Unreadable bool
	Overlong   int
	Skipped    map[string]int
}

// Scan calls add for visible files and directories relative to root. Returning false stops the walk.
func Scan(ctx context.Context, root, ignoreRoot string, report *Report, add func(string, bool) bool) bool {
	tracked, repo := trackedPaths(ctx, root)
	report.Repository = repo
	var inherited []ignoreRule
	var prefix string
	if rel, err := filepath.Rel(ignoreRoot, root); !repo && err == nil && rel != "." && filepath.IsLocal(rel) {
		for _, part := range strings.Split(filepath.ToSlash(rel), "/") {
			inherited = readIgnoreRules(filepath.Join(ignoreRoot, filepath.FromSlash(prefix)), prefix, inherited)
			prefix = path.Join(prefix, part)
		}
	}
	frontier := []scanFolder{{rules: inherited}}
	// Publish ancestors when they have a visible descendant. This leaves an
	// ignored-only directory out, while retaining genuinely empty folders.
	dirs := make(map[string]bool)
	publish := func(rel string, dir bool) bool {
		if dir && dirs[rel] {
			return true
		}
		if dir {
			dirs[rel] = true
		}
		if !add(rel, dir) {
			return false
		}
		for ancestor := path.Dir(rel); ancestor != "." && !dirs[ancestor]; ancestor = path.Dir(ancestor) {
			dirs[ancestor] = true
			if !add(ancestor, true) {
				return false
			}
		}
		return true
	}
	type candidate struct {
		rel   string
		dir   bool
		rules []ignoreRule
	}
	for len(frontier) > 0 && ctx.Err() == nil {
		var candidates []candidate
		var input bytes.Buffer
		for _, folder := range frontier {
			if ctx.Err() != nil {
				return false
			}
			disk := filepath.Join(root, filepath.FromSlash(folder.rel))
			children, err := os.ReadDir(disk)
			if err != nil {
				report.Unreadable = true
				if folder.rel == "" {
					report.RootError = err
					return false
				}
				continue
			}
			if len(children) == 0 && folder.rel != "" && !publish(folder.rel, true) {
				return true
			}
			rules := folder.rules
			if !repo {
				rules = readIgnoreRules(disk, strings.TrimPrefix(path.Join(prefix, folder.rel), "./"), rules)
			}
			for _, entry := range children {
				name := entry.Name()
				if name == ".git" || !SafeName(name) {
					continue
				}
				if !repo && skipPlainName(name) {
					if report.Skipped == nil {
						report.Skipped = map[string]int{}
					}
					report.Skipped[name]++
					continue
				}
				rel := path.Join(folder.rel, name)
				if len(rel) > 2048 {
					report.Overlong++
					continue
				}
				if !entry.IsDir() && !entry.Type().IsRegular() && entry.Type()&os.ModeSymlink == 0 {
					continue
				}
				if !repo && plainIgnored(path.Join(prefix, rel), entry.IsDir(), rules) {
					continue
				}
				candidates = append(candidates, candidate{rel, entry.IsDir(), rules})
				if repo && tracked[rel] == 0 {
					input.WriteString("./" + rel)
					input.WriteByte(0)
				}
			}
		}
		ignored := make(map[string]bool)
		if repo && input.Len() > 0 {
			out, err := indexGit(ctx, root, input.Bytes(), "check-ignore", "--no-index", "-z", "--stdin")
			var status *exec.ExitError
			if err != nil && !(errors.As(err, &status) && status.ExitCode() == 1) {
				return false
			}
			for _, rel := range bytes.Split(out, []byte{0}) {
				ignored[strings.TrimPrefix(string(rel), "./")] = true
			}
		}
		frontier = nil
		for _, e := range candidates {
			if ctx.Err() != nil {
				return false
			}
			if ignored[e.rel] {
				continue
			}
			if e.dir {
				_, err := os.Lstat(filepath.Join(root, filepath.FromSlash(e.rel), ".git"))
				if err != nil && tracked[e.rel] != 's' {
					frontier = append(frontier, scanFolder{e.rel, e.rules})
					continue
				}
			}
			if !publish(e.rel, e.dir) {
				return true
			}
		}
	}
	return ctx.Err() == nil
}

func indexGit(ctx context.Context, root string, stdin []byte, args ...string) ([]byte, error) {
	args = append([]string{"--no-optional-locks", "-c", "core.fsmonitor=false"}, args...)
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = root
	// The parent process may be running from a Git hook or alternate index.
	// Each picker root supplies its own worktree and index.
	cmd.Env = slices.DeleteFunc(cmd.Environ(), func(binding string) bool {
		key, _, _ := strings.Cut(binding, "=")
		switch key {
		case "GIT_DIR", "GIT_WORK_TREE", "GIT_COMMON_DIR", "GIT_INDEX_FILE", "GIT_PREFIX":
			return true
		}
		return false
	})
	cmd.Stdin = bytes.NewReader(stdin)
	return cmd.Output()
}

func trackedPaths(ctx context.Context, root string) (map[string]byte, bool) {
	out, err := indexGit(ctx, root, nil, "ls-files", "--stage", "-z", "--", ".")
	if err != nil {
		return nil, false
	}
	// An ignored launch root follows fx's plain-directory discovery rules.
	if _, err = indexGit(ctx, root, nil, "check-ignore", "--quiet", "--no-index", "--", "."); err == nil {
		return nil, false
	}
	tracked := make(map[string]byte)
	for _, raw := range bytes.Split(out, []byte{0}) {
		mode, name, ok := bytes.Cut(raw, []byte{'\t'})
		if !ok {
			continue
		}
		rel := string(name)
		tracked[rel] = 'f'
		if bytes.HasPrefix(mode, []byte("160000 ")) {
			tracked[rel] = 's'
		}
		for d := path.Dir(rel); d != "." && tracked[d] == 0; d = path.Dir(d) {
			tracked[d] = 'd'
		}
	}
	return tracked, true
}

func skipPlainName(s string) bool {
	switch s {
	case ".git", ".zig-cache", "zig-out", "node_modules", ".next", "dist", "build", "coverage":
		return true
	}
	return false
}

type ignoreRule struct {
	base, pattern          string
	include, dir, anchored bool
}

func readIgnoreRules(disk, base string, inherited []ignoreRule) []ignoreRule {
	name := filepath.Join(disk, ".gitignore")
	info, err := os.Lstat(name)
	if err != nil || !info.Mode().IsRegular() || info.Size() > 1<<20 {
		return inherited
	}
	f, err := os.Open(name)
	if err != nil {
		return inherited
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, 1<<20))
	if err != nil {
		return inherited
	}
	rules := slices.Clip(inherited)
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimRight(line, " \r")
		if line == "" || line[0] == '#' {
			continue
		}
		p, include := strings.CutPrefix(line, "!")
		p, dir := strings.CutSuffix(p, "/")
		anchored := strings.Contains(p, "/")
		p = strings.TrimPrefix(p, "/")
		if p != "" {
			rules = append(rules, ignoreRule{base, p, include, dir, anchored})
		}
	}
	return rules
}

func plainIgnored(rel string, dir bool, rules []ignoreRule) bool {
	ignored := false
	for _, r := range rules {
		if r.dir && !dir {
			continue
		}
		name := path.Base(rel)
		if r.anchored {
			name = strings.TrimPrefix(rel, r.base+"/")
		}
		if matchIgnore(r.pattern, name) {
			ignored = !r.include
		}
	}
	return ignored
}

func matchIgnore(pattern, name string) bool {
	if !strings.Contains(pattern, "**") {
		ok, _ := path.Match(pattern, name)
		return ok
	}
	// Match path components independently so **/ can consume zero or more.
	parts := strings.Split(name, "/")
	reachable := make([]bool, len(parts)+1)
	reachable[0] = true
	for _, p := range strings.Split(pattern, "/") {
		if p == "**" {
			for i := range parts {
				reachable[i+1] = reachable[i+1] || reachable[i]
			}
		} else {
			for i := len(parts) - 1; i >= 0; i-- {
				ok, _ := path.Match(p, parts[i])
				reachable[i+1] = reachable[i] && ok
			}
			reachable[0] = false
		}
	}
	return reachable[len(parts)]
}

func SafeName(name string) bool {
	return utf8.ValidString(name) && !strings.ContainsFunc(name, func(r rune) bool { return unicode.IsControl(r) || unicode.In(r, unicode.Cf) })
}
