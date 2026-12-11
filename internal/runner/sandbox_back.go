package runner

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"gx/internal/safepath"
)

const backMaxFiles = 2000
const backMaxBytes = 64 << 20

type backFile struct {
	Rel   string `json:"rel"`
	Size  int64  `json:"size"`
	Mtime int64  `json:"mtime_ns"`
}

func backBaseline(ctx context.Context, root string, roots []string) (map[string]backFile, error) {
	l := syncListing{nodes: map[string]os.FileInfo{}, complete: true}
	if err := l.addRoots(ctx, root, roots); err != nil {
		return nil, err
	}
	files := make(map[string]backFile, len(l.nodes))
	for rel, info := range l.nodes {
		files[rel] = backFile{rel, info.Size(), info.ModTime().UnixNano()}
	}
	return files, nil
}

type backReport struct {
	Written, Kept int
	backSkips
	OverLimit, Untracked int
	Bytes                int64
	Overflow             []string
}

func (r backReport) writeNotes(w io.Writer, isolated bool) {
	limit := "past this run's limit of 2,000 files or 64 MiB; the next run brings them back"
	if isolated {
		limit = "past this run's limit of 2,000 files or 64 MiB; the isolated sandbox is discarded"
	}
	for _, reason := range []struct {
		n    int
		text string
	}{
		{r.Kind, "not regular files"}, {r.Path, "outside the repository"}, {r.Git, "inside .git"},
		{r.Case, "the name differs in case from a file on this machine"},
		{r.Folder, "a folder on this machine is a link or a file"}, {r.Big, "over 64 MiB"},
		{r.OverLimit, limit}, {r.Untracked, "too many files left in the sandbox to track; copy them another way"},
	} {
		if reason.n > 0 {
			fmt.Fprintf(w, "gx: %d %s not brought back: %s\n", reason.n, fileNoun(reason.n), reason.text)
		}
	}
	if r.Kept > 0 {
		fmt.Fprintf(w, "gx: kept your version of %d %s changed on this machine during the run\n", r.Kept, fileNoun(r.Kept))
	}
}

type backSkips struct {
	Kind, Path, Git, Case, Folder, Big int
}

// Classify a rejected name without emitting untrusted archive text.
func (s *backSkips) rejects(rel string) bool {
	if validBackName(rel) {
		return false
	}
	for _, part := range strings.Split(rel, "/") {
		if gitPathComponent(part) {
			s.Git++
			return true
		}
	}
	s.Path++
	return true
}

type backArchive struct {
	root     string
	tracked  map[string]syncRecord
	brought  *broughtHistory
	baseline map[string]backFile
	record   func(string, syncRecord, bool) error
}

func validBackName(rel string) bool {
	if len(rel) > 1024 || !validSyncName(rel) {
		return false
	}
	if runtime.GOOS == "windows" {
		for _, part := range strings.Split(rel, "/") {
			if strings.ContainsAny(part, "~:") || strings.HasSuffix(part, ".") || strings.HasSuffix(part, " ") {
				return false
			}
		}
	}
	return true
}

func (a backArchive) apply(ctx context.Context, compressed io.Reader) (backReport, error) {
	var report backReport
	z, err := gzip.NewReader(ctxReader{ctx, compressed})
	if err != nil {
		return report, err
	}
	defer z.Close()
	// Allow for tar headers, padding and long filenames in addition to file data.
	inflated := &io.LimitedReader{R: z, N: 96 << 20}
	tr := tar.NewReader(inflated)
	seen := map[string]bool{}
	for {
		h, err := tr.Next()
		if err == io.EOF {
			// Consume the trailer so a damaged gzip is reported to the caller.
			_, err = io.Copy(io.Discard, inflated)
			if inflated.N == 0 {
				return report, errors.New("returned tar exceeds its size limit")
			}
			return report, err
		}
		if err != nil {
			return report, err
		}
		rel := strings.TrimPrefix(h.Name, "./")
		if seen[rel] {
			continue
		}
		if len(seen) >= 100000 {
			return report, errors.New("too many returned archive entries")
		}
		seen[rel] = true
		if h.Typeflag != tar.TypeReg {
			report.Kind++
			continue
		}
		if report.rejects(rel) {
			continue
		}
		if h.Size > backMaxBytes {
			report.Big++
			continue
		}
		if err := a.applyFile(ctx, rel, h, tr, &report); err != nil {
			return report, err
		}
	}
}

var errBackFolder = errors.New("a parent is a link or file")
var errBackCase = errors.New("local name has a different spelling")

func exactBackName(parent *os.File, name string) (bool, error) {
	dir, err := safepath.Open(parent.Name(), true)
	if err != nil {
		return false, err
	}
	defer dir.Close()
	for {
		names, err := dir.Readdirnames(128)
		for _, n := range names {
			if n == name {
				return true, nil
			}
		}
		if err == io.EOF {
			return false, nil
		}
		if err != nil {
			return false, err
		}
	}
}

// Keep each ancestor open through installation. A link or a case alias at any
// level must never redirect a returned file.
func backParent(root, rel string) (*os.File, func(), error) {
	parent, err := safepath.Open(root, true)
	if err != nil {
		return nil, nil, err
	}
	dirs := []*os.File{parent}
	closeAll := func() {
		for i := len(dirs) - 1; i >= 0; i-- {
			dirs[i].Close()
		}
	}
	parts := strings.Split(rel, "/")
	for _, part := range parts[:len(parts)-1] {
		child, err := consentDir(parent, part)
		if err != nil {
			info, lerr := os.Lstat(filepath.Join(parent.Name(), part))
			closeAll()
			if lerr == nil && !info.IsDir() {
				return nil, nil, errBackFolder
			}
			return nil, nil, err
		}
		dirs = append(dirs, child)
		ok, err := exactBackName(parent, part)
		if err != nil || !ok {
			closeAll()
			if err != nil {
				return nil, nil, err
			}
			return nil, nil, errBackCase
		}
		parent = child
	}
	return parent, closeAll, nil
}

func (a backArchive) applyFile(ctx context.Context, rel string, h *tar.Header, r io.Reader, rep *backReport) error {
	parent, closeAll, err := backParent(a.root, rel)
	if errors.Is(err, errBackCase) {
		rep.Case++
		return nil
	}
	if errors.Is(err, errBackFolder) {
		rep.Folder++
		return nil
	}
	if err != nil {
		return err
	}
	defer closeAll()
	var nonce [16]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return err
	}
	tmp := ".gx-bring-back." + hex.EncodeToString(nonce[:]) + ".tmp"
	mode := os.FileMode(0644)
	if h.Mode&0111 != 0 {
		mode = 0755
	}
	f, err := newBackTemp(parent, tmp, mode)
	if err != nil {
		return err
	}
	defer removeStateFile(parent, tmp)
	hash := sha256.New()
	_, err = io.CopyN(io.MultiWriter(f, hash), ctxReader{ctx, r}, h.Size)
	info, statErr := f.Stat()
	if err = errors.Join(err, statErr, f.Close()); err != nil {
		return err
	}
	sum := hex.EncodeToString(hash.Sum(nil))
	old, tracked := a.tracked[rel]
	if tracked && old.Hash == sum {
		return nil
	}
	base := filepath.Base(filepath.FromSlash(rel))
	dest := filepath.Join(parent.Name(), base)
	target, err := os.Lstat(dest)
	exists := err == nil
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	start, hadBaseline := a.baseline[rel]
	if exists {
		ok, err := exactBackName(parent, base)
		if err != nil {
			return err
		}
		if !ok {
			rep.Case++
			return nil
		}
		if !target.Mode().IsRegular() {
			rep.Kept++
			return nil
		}
		current, err := safepath.Open(dest, false)
		if err != nil {
			return err
		}
		hash.Reset()
		_, err = io.Copy(hash, ctxReader{ctx, current})
		current.Close()
		if err != nil {
			return err
		}
		local := hex.EncodeToString(hash.Sum(nil))
		if local == sum {
			return nil
		}
		match := local == old.Hash
		if !tracked {
			match = (hadBaseline && target.Size() == start.Size && target.ModTime().UnixNano() == start.Mtime) || local == a.brought.lookup(rel).Hash
		}
		if !match {
			rep.Kept++
			return nil
		}
	} else if tracked || hadBaseline {
		rep.Kept++
		return nil
	}
	if rep.Written >= backMaxFiles || rep.Bytes+h.Size > backMaxBytes {
		rep.Overflow = append(rep.Overflow, rel)
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if exists {
		now, err := os.Lstat(dest)
		if errors.Is(err, os.ErrNotExist) || err == nil && (!os.SameFile(target, now) || target.Size() != now.Size() || !target.ModTime().Equal(now.ModTime())) {
			rep.Kept++
			return nil
		}
		if err != nil {
			return err
		}
	}
	if err := installBackTemp(parent, tmp, base, exists); err != nil {
		if errors.Is(err, os.ErrExist) {
			rep.Kept++
			return nil
		}
		return err
	}
	rec := syncRecord{Size: h.Size, Mtime: info.ModTime().UnixNano(), Hash: sum}
	if a.record != nil {
		if err := a.record(rel, rec, tracked); err != nil {
			return err
		}
	}
	if tracked {
		a.tracked[rel] = rec
	} else {
		a.brought.returned(rel, rec)
	}
	rep.Written++
	rep.Bytes += h.Size
	return nil
}
