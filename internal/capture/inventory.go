package capture

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"gx/internal/safepath"
)

// candidates reads the user's index without refreshing or locking it. Index
// stage entries can repeat a path during a merge; capture its worktree once.
func (r repository) candidates(ctx context.Context) ([]candidate, error) {
	pathspec := []string{"--", "."}
	if r.profilePath != "" {
		pathspec = append(pathspec, ":(top,exclude,literal)"+r.profilePath)
	}
	tracked, err := git(ctx, r.workTree, "ls-files", "-t", "--stage", "-z")
	if err != nil {
		return nil, err
	}
	entries := make(map[string]candidate)
	needHead := false
	profileTracked := false
	for _, line := range bytes.Split(tracked, []byte{0}) {
		if len(line) == 0 {
			continue
		}
		header, raw, ok := bytes.Cut(line, []byte{'\t'})
		parts := strings.Fields(string(header))
		if !ok || len(parts) != 4 {
			return nil, errors.New("invalid capture index entry")
		}
		path := string(raw)
		if !validPath(path) {
			return nil, errors.New("invalid capture index path")
		}
		if r.profilePath != "" && (path == r.profilePath || strings.HasPrefix(path, r.profilePath+"/")) {
			profileTracked = true
			continue
		}
		if _, exists := entries[path]; exists {
			continue
		}
		newSensitive := sensitive(path)
		entries[path] = candidate{path: path, mode: parts[1], object: parts[2], tracked: true, skipWorktree: parts[0] == "S", gitlink: parts[1] == "160000", newInIndex: newSensitive}
		needHead = needHead || newSensitive
	}
	if needHead {
		// A newly staged secret remains excluded unless HEAD proves the
		// name was committed. An unborn HEAD has no such paths.
		head, err := git(ctx, r.workTree, "ls-tree", "-r", "--name-only", "-z", "HEAD")
		if err == nil {
			for _, p := range bytes.Split(head, []byte{0}) {
				path := string(p)
				if c, ok := entries[path]; ok && c.newInIndex {
					c.newInIndex = false
					entries[path] = c
				}
			}
		}
	}
	untracked, err := git(ctx, r.workTree, append([]string{"ls-files", "--others", "--exclude-standard", "-z"}, pathspec...)...)
	if err != nil {
		return nil, err
	}
	for _, line := range bytes.Split(untracked, []byte{0}) {
		if len(line) == 0 {
			continue
		}
		path := strings.TrimSuffix(string(line), "/")
		if !validPath(path) {
			return nil, errors.New("invalid untracked capture path")
		}
		if _, exists := entries[path]; !exists {
			entries[path] = candidate{path: path, gitlink: line[len(line)-1] == '/'}
		}
	}
	list := make([]candidate, 0, len(entries))
	for _, c := range entries {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if err := r.statCandidate(&c); err != nil {
			return nil, err
		}
		list = append(list, c)
	}
	if profileTracked {
		list = append(list, candidate{path: r.profilePath, privateKey: true})
	}
	return list, nil
}

func (r repository) statCandidate(c *candidate) error {
	local, err := filepath.Localize(c.path)
	if err != nil {
		return err
	}
	path := filepath.Join(r.workTree, local)
	// Git sees a tracked path below a replaced or symlinked directory as
	// deleted. Never follow that directory to inspect its old children.
	dir := filepath.Dir(path)
	real, err := filepath.EvalSymlinks(dir)
	if os.IsNotExist(err) || errors.Is(err, syscall.ENOTDIR) || (err == nil && real != dir) {
		c.missing = true
		return nil
	}
	if err != nil {
		return err
	}
	parent, err := os.Stat(dir)
	if err != nil {
		return err
	}
	if !parent.IsDir() {
		c.missing = true
		return nil
	}
	info, err := os.Lstat(path)
	if os.IsNotExist(err) {
		c.missing = true
		return nil
	}
	if err != nil {
		return err
	}
	c.size = info.Size()
	switch {
	case info.Mode().IsRegular():
		if c.tracked || sensitive(c.path) || c.size > maxUntrackedBytes {
			return nil
		}
		f, err := safepath.Open(path, false)
		if err != nil {
			return err
		}
		defer f.Close()
		var prefix [4096]byte
		n, err := io.ReadFull(f, prefix[:])
		if err != nil && err != io.EOF && err != io.ErrUnexpectedEOF {
			return err
		}
		c.privateKey = bytes.Contains(prefix[:n], []byte("PRIVATE KEY-----"))
	case info.Mode()&os.ModeSymlink != 0:
	case info.IsDir():
		c.missing = c.tracked && !c.gitlink
		c.gitlink = true
	default:
		c.missing = true
	}
	return nil
}
