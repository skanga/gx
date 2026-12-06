package terminal

import (
	"context"
	"gx/internal/filetree"
	"path/filepath"
	"strings"
)

// The scanner owns a catalog until publication. Searches then share its immutable entries.
type fileCatalog struct {
	ctx         context.Context
	roots       []string
	entries     []indexedPath
	unavailable bool
}

// Keep ranking scores and highlighted spans only for the short result list.
type indexedPath struct {
	path, disk string
	dir        bool
}

const maxIndexEntries = 100000

func (c *fileCatalog) build() bool {
	seen := make(map[string]bool)
	var entries []indexedPath
	readable := false
	for i, root := range c.roots {
		ok := filetree.Scan(c.ctx, root, root, &filetree.Report{}, func(rel string, dir bool) bool {
			disk := filepath.Join(root, filepath.FromSlash(rel))
			if !seen[disk] {
				seen[disk] = true
				display := rel
				if i != 0 {
					display = filepath.ToSlash(disk)
					if !filetree.SafeName(display) {
						return true
					}
				}
				if dir {
					display += "/"
				}
				entries = append(entries, indexedPath{path: display, disk: disk, dir: dir})
			}
			return len(entries) < maxIndexEntries
		})
		readable = readable || ok
		if c.ctx.Err() != nil {
			return false
		}
		if len(entries) >= maxIndexEntries {
			break
		}
	}
	c.entries = entries
	c.unavailable = !readable && len(entries) == 0
	return true
}

func (c *fileCatalog) search(job fileJob) fileResult {
	result := fileResult{picker: job.picker, status: noMatchingFiles}
	if c.unavailable {
		result.status = filesUnavailable
		return result
	}
	matcher := newFileMatcher(job.picker.query.name)
	for _, entry := range c.entries {
		if job.ctx.Err() != nil {
			break
		}
		name := strings.TrimSuffix(entry.path, "/")
		if score, _, ok := matcher.score(name, false); ok {
			result.add(fileMatch{path: entry.path, disk: entry.disk, dir: entry.dir, score: score})
		}
	}
	result.highlight(matcher, 0)
	return result
}
