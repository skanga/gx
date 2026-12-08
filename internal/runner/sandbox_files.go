package runner

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"gx/internal/filetree"
	"gx/internal/safepath"
)

type syncRecord struct {
	Size  int64  `json:"size"`
	Mtime int64  `json:"mtime_ns"`
	Hash  string `json:"sha256"`
}

type syncEntry struct {
	name   string
	info   os.FileInfo
	record syncRecord
	link   string
}

type syncListing struct {
	excludes            string
	excludesUnavailable bool
	nodes               map[string]os.FileInfo
	missing             []string
	complete            bool
}

func validSyncName(rel string) bool {
	if !fs.ValidPath(rel) || rel == "." || strings.ContainsRune(rel, 0) || !filepath.IsLocal(filepath.FromSlash(rel)) {
		return false
	}
	for _, part := range strings.Split(rel, "/") {
		if gitPathComponent(part) {
			return false
		}
	}
	return filepath.ToSlash(filepath.FromSlash(rel)) == rel
}

// Git ignores these format characters when comparing names on HFS+.
func gitPathComponent(part string) bool {
	return strings.EqualFold(strings.Map(func(r rune) rune {
		switch {
		case r >= 0x200c && r <= 0x200f, r >= 0x202a && r <= 0x202e, r >= 0x206a && r <= 0x206f, r == 0xfeff:
			return -1
		case r == 0x131:
			return 'i'
		}
		return r
	}, part), ".git")
}

func listSyncFiles(ctx context.Context, root string, includes []string) (syncListing, error) {
	l := syncListing{nodes: make(map[string]os.FileInfo), complete: true}
	var report filetree.Report
	var scanErr error
	ok := filetree.Scan(ctx, root, root, &report, func(rel string, dir bool) bool {
		if dir {
			return true
		}
		if !validSyncName(rel) {
			scanErr = errors.New("unsafe path in repository listing")
			return false
		}
		info, err := os.Lstat(filepath.Join(root, filepath.FromSlash(rel)))
		if errors.Is(err, os.ErrNotExist) {
			return true
		}
		if err != nil {
			scanErr = err
			return false
		}
		if info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
			l.nodes[rel] = info
		}
		if len(l.nodes) >= 100000 {
			l.complete = false
			return false
		}
		return true
	})
	if err := ctx.Err(); err != nil {
		return l, err
	}
	if report.RootError != nil {
		return l, report.RootError
	}
	if scanErr != nil {
		return l, scanErr
	}
	if !ok {
		return l, errors.New("repository scan failed")
	}
	if !report.Repository {
		if _, err := os.Lstat(filepath.Join(root, ".git")); err == nil {
			return l, errors.New("could not read repository ignore rules")
		}
	}
	if report.Repository {
		var available bool
		l.excludes, available = filetree.SandboxExcludes(ctx, root, func(rel string) bool { return l.nodes[rel] != nil })
		l.excludesUnavailable = !available
		l.complete = l.complete && available
	}
	l.complete = l.complete && !report.Unreadable && report.Overlong == 0
	err := l.addRoots(ctx, root, includes)
	return l, err
}

func (l *syncListing) addRoots(ctx context.Context, root string, includes []string) error {
	deadline := time.Now().Add(5 * time.Second)
	remaining := 10000
	var visit func(string) error
	visit = func(rel string) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if !validSyncName(rel) {
			return os.ErrInvalid
		}
		full := filepath.Join(root, filepath.FromSlash(rel))
		parent, err := safepath.Open(filepath.Dir(full), true)
		if err != nil {
			return err
		}
		parent.Close()
		info, err := os.Lstat(full)
		if err != nil {
			return err
		}
		if info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
			l.nodes[rel] = info
			return nil
		}
		if !info.IsDir() {
			return os.ErrInvalid
		}
		dir, err := safepath.Open(full, true)
		if err != nil {
			return err
		}
		defer dir.Close()
		for {
			entries, err := dir.ReadDir(128)
			for _, e := range entries {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				if remaining <= 0 || time.Now().After(deadline) {
					l.complete = false
					return nil
				}
				remaining--
				if gitPathComponent(e.Name()) {
					continue
				}
				if !e.IsDir() && !e.Type().IsRegular() && e.Type()&os.ModeSymlink == 0 {
					continue
				}
				if err := visit(path.Join(rel, e.Name())); err != nil {
					return err
				}
			}
			if err == io.EOF {
				return nil
			}
			if err != nil {
				return err
			}
		}
	}
	for _, rel := range includes {
		if err := visit(rel); err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if errors.Is(err, os.ErrNotExist) || errors.Is(err, os.ErrInvalid) || hasLinkParent(root, rel) {
				l.missing = append(l.missing, rel)
				continue
			}
			return err
		}
	}
	return nil
}

func hasLinkParent(root, rel string) bool {
	if !validSyncName(rel) {
		return true
	}
	dir := root
	parts := strings.Split(rel, "/")
	for _, part := range parts[:len(parts)-1] {
		dir = filepath.Join(dir, part)
		info, err := os.Lstat(dir)
		if err != nil {
			return false
		}
		if !info.IsDir() {
			return true
		}
	}
	return false
}

type syncPlan struct {
	changed []syncEntry
	removed []string
	next    map[string]syncRecord
}

type ctxReader struct {
	ctx context.Context
	r   io.Reader
}

func (r ctxReader) Read(b []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.r.Read(b)
}

func planSync(ctx context.Context, root string, l syncListing, prior map[string]syncRecord) (syncPlan, error) {
	p := syncPlan{next: make(map[string]syncRecord, len(l.nodes))}
	for rel, record := range prior {
		if !validSyncName(rel) {
			return p, errors.New("unsafe path in sync record")
		}
		if l.nodes[rel] == nil && l.complete {
			p.removed = append(p.removed, rel)
		} else {
			p.next[rel] = record
		}
	}
	var total int64
	for rel, info := range l.nodes {
		if err := ctx.Err(); err != nil {
			return p, err
		}
		record := syncRecord{Size: info.Size(), Mtime: info.ModTime().UnixNano()}
		old, ok := prior[rel]
		if ok && record.Size == old.Size && record.Mtime == old.Mtime {
			continue
		}
		full := filepath.Join(root, filepath.FromSlash(rel))
		link := ""
		hash := sha256.New()
		if info.Mode()&os.ModeSymlink != 0 {
			var err error
			link, err = syncLink(full)
			if err != nil {
				return p, err
			}
			io.WriteString(hash, link)
		} else {
			f, err := safepath.Open(full, false)
			if err != nil {
				return p, err
			}
			n, err := io.Copy(hash, ctxReader{ctx, f})
			f.Close()
			if err != nil {
				return p, err
			}
			if n != record.Size {
				return p, errors.New("file changed during scan")
			}
		}
		record.Hash = fmt.Sprintf("%x", hash.Sum(nil))
		if ok && record.Hash == old.Hash {
			continue
		}
		if record.Size > (512<<20)-total {
			return p, errors.New("more than 536870912 bytes in one push")
		}
		total += record.Size
		p.changed = append(p.changed, syncEntry{rel, info, record, link})
		p.next[rel] = record
	}
	sort.Strings(p.removed)
	sort.Slice(p.changed, func(i, j int) bool { return p.changed[i].name < p.changed[j].name })
	return p, nil
}
