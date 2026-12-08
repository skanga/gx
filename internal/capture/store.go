package capture

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"gx/internal/filelock"
	"gx/internal/safepath"
)

var (
	errInvalidRequest = errors.New("invalid capture request")
	errSparseIndex    = errors.New("sparse Git index")
	sessionName       = regexp.MustCompile(`^[A-Za-z0-9_-][A-Za-z0-9._-]{0,254}$`)
)

func validSessionName(name string) bool {
	return name != "index.jsonl" && name != "index.lock" && sessionName.MatchString(name)
}

type snapshot struct {
	packDue                                   bool
	workTree, head, ref, commit, tree, format string
	comparable                                bool
	excluded                                  []exclusion
}

func captureKey(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:16])
}

// save builds a self-contained commit in gx's repository. A single
// fast-import process streams blobs directly into a pack and publishes the
// session ref only after every file and the required final "done" command.
func save(parentCtx context.Context, folder, profile, session, phase string) (_ snapshot, err error) {
	routineDeadline := time.Now().Add(2 * time.Second)
	ctx, cancel := context.WithDeadline(parentCtx, routineDeadline)
	defer cancel()
	setupComplete := false
	defer func() {
		if !setupComplete && err != nil && !errors.Is(err, filelock.ErrBusy) && ctx.Err() != nil {
			err = ctx.Err()
		}
	}()
	if !validSessionName(session) || !filepath.IsAbs(folder) || (phase != "start" && phase != "end") || !filepath.IsAbs(profile) {
		return snapshot{}, errInvalidRequest
	}
	profile, err = filepath.EvalSymlinks(profile)
	if err != nil {
		return snapshot{}, err
	}
	r, err := discover(ctx, folder, profile)
	if err != nil {
		return snapshot{}, err
	}
	used, packDue, err := measureProfile(ctx, filepath.Join(profile, "captures"))
	if err == nil && used > budgetBytes {
		return snapshot{}, errBudget
	}
	if err != nil {
		return snapshot{}, err
	}
	identity := r.gitDir
	if identity != filepath.Join(r.workTree, ".git") {
		identity += "\x00" + r.workTree
	}
	s := snapshot{packDue: packDue, workTree: r.workTree, ref: "refs/gx/sessions/" + captureKey(session) + "/" + captureKey(identity)}
	// Use a verified commit ID as metadata; it is never a parent in the store.
	if head, err := git(ctx, r.workTree, "rev-parse", "--verify", "HEAD^{commit}"); err == nil {
		s.head = strings.TrimSuffix(string(head), "\n")
	}
	format, err := git(ctx, r.workTree, "rev-parse", "--show-object-format")
	if err != nil {
		return snapshot{}, err
	}
	algo := strings.TrimSpace(string(format))
	if algo != "sha1" && algo != "sha256" {
		return snapshot{}, errors.New("unknown Git object format")
	}
	s.format = algo
	if err := r.readIndexSettings(ctx); err != nil {
		return s, err
	}
	// The profile itself may be reached through a symlink. Once inside it,
	// require actual directories for each part we own before opening Git.
	base := profile
	for _, part := range []string{"captures", captureKey(r.commonDir)} {
		base = filepath.Join(base, part)
		if err := privateSubdir(base); err != nil {
			return snapshot{}, err
		}
	}
	lock, err := lockStore(ctx, base)
	if err != nil {
		return snapshot{}, err
	}
	defer lock.Close()
	if err := os.RemoveAll(filepath.Join(base, conversionScratch)); err != nil {
		return snapshot{}, err
	}
	store := filepath.Join(base, "store.git")
	if err := privateSubdir(store); err != nil {
		return snapshot{}, err
	}
	setupStarted := time.Now()
	deadline, missing, err := captureDeadline(ctx, store, captureKey(identity), routineDeadline, setupStarted)
	if err != nil {
		return snapshot{}, err
	}
	if err := ctx.Err(); err != nil {
		return snapshot{}, err
	}
	setupComplete = true
	captureCtx, finish := context.WithDeadline(parentCtx, deadline)
	defer finish()
	result, err := saveObjects(captureCtx, r, base, store, session, phase, s, missing)
	if err != nil && captureCtx.Err() != nil {
		return result, captureCtx.Err()
	}
	return result, err
}

// saveObjects runs under the store lock and the budget selected during setup.
func saveObjects(ctx context.Context, r repository, base, store, session, phase string, s snapshot, missing bool) (snapshot, error) {
	if missing {
		if _, err := git(ctx, base, "init", "--quiet", "--bare", "--template=", "--object-format="+s.format, store); err != nil {
			return snapshot{}, err
		}
	}
	entries, err := r.candidates(ctx)
	if err != nil {
		return snapshot{}, err
	}
	sel, err := selectPaths(entries, nil, maxUntrackedBytes, maxUntrackedFiles)
	if err != nil {
		return snapshot{}, err
	}
	byPath := make(map[string]candidate, len(entries))
	for _, entry := range entries {
		byPath[entry.path] = entry
	}
	s.excluded = sel.excluded
	// Content conversions run in the private index. Repository-configured
	// filters and info/attributes are intentionally absent there.
	convert, match, err := r.conversionSettings(ctx, byPath, sel.read)
	if err != nil {
		return snapshot{}, err
	}
	s.comparable = len(sel.excluded) == 0 && match
	var conversion *conversionIndex
	if convert {
		defer os.RemoveAll(filepath.Join(base, conversionScratch))
		conversion, err = newConversionIndex(ctx, base, s.format, r)
		if err != nil {
			return snapshot{}, err
		}
		s.comparable = s.comparable && !conversion.skippedAttributes
		for _, p := range sel.keepIndex {
			if filepath.Base(p) == ".gitattributes" {
				conversion.seedEntry(byPath[p])
			}
		}
	}
	parent, err := git(ctx, store, "for-each-ref", "--format=%(objectname)", s.ref)
	if err != nil {
		return snapshot{}, err
	}
	cmd := gitCmd(ctx, store, "-c", "core.logAllRefUpdates=false", "fast-import", "--quiet", "--done")
	input, err := cmd.StdinPipe()
	if err != nil {
		return snapshot{}, err
	}
	if err := cmd.Start(); err != nil {
		input.Close()
		return snapshot{}, err
	}
	w := bufio.NewWriter(input)
	message := "gx capture " + session + " " + phase + "\n"
	fmt.Fprintf(w, "commit %s\ncommitter gx <gx@localhost> %d +0000\ndata %d\n%s\n", s.ref, time.Now().Unix(), len(message), message)
	if len(parent) > 0 {
		fmt.Fprintf(w, "from %s\n", strings.TrimSpace(string(parent)))
	}
	fmt.Fprintln(w, "deleteall")
	for _, path := range sel.read {
		if err = ctx.Err(); err != nil {
			break
		}
		if err = r.writeEntry(ctx, w, byPath[path], false, conversion); err != nil {
			break
		}
	}
	if err == nil {
		for _, path := range sel.keepIndex {
			if err = r.writeEntry(ctx, w, byPath[path], true, nil); err != nil {
				break
			}
		}
	}
	if err == nil && conversion != nil {
		err = conversion.finish(ctx, w)
	}
	if err == nil {
		fmt.Fprint(w, "\ndone\n")
		err = w.Flush()
	}
	closeErr := input.Close()
	waitErr := cmd.Wait()
	if err = errors.Join(err, closeErr, waitErr); err != nil {
		return snapshot{}, err
	}
	ids, err := git(ctx, store, "rev-parse", s.ref, s.ref+"^{tree}")
	if err != nil {
		return snapshot{}, err
	}
	parts := strings.Fields(string(ids))
	if len(parts) != 2 {
		return snapshot{}, errors.New("invalid capture ref")
	}
	s.commit, s.tree = parts[0], parts[1]
	return s, nil
}

// gx rebuilds its index for each capture. A retained ref for the worktree
// records successful setup across sessions, including after Git packs refs.
func captureDeadline(ctx context.Context, store, worktreeKey string, routine, started time.Time) (time.Time, bool, error) {
	_, err := os.Stat(filepath.Join(store, "HEAD"))
	missing := os.IsNotExist(err)
	if err != nil && !missing {
		return time.Time{}, false, err
	}
	if !missing {
		refs, err := git(ctx, store, "for-each-ref", "--count=1", "--format=%(refname)", "refs/gx/sessions/*/"+worktreeKey)
		if err != nil {
			return time.Time{}, false, err
		}
		if len(refs) != 0 {
			return routine, false, nil
		}
	}
	first := started.Add(10 * time.Second)
	if routine.After(first) {
		first = routine
	}
	return first, missing, nil
}

// Git fast-import paths use C-style quoting, including octal escapes for
// arbitrary bytes; Go's Unicode and hexadecimal escapes are different.
func quotedPath(path string) string {
	var b strings.Builder
	b.WriteByte('"')
	for i := 0; i < len(path); i++ {
		c := path[i]
		switch {
		case c == '"' || c == '\\':
			b.WriteByte('\\')
			b.WriteByte(c)
		case c < 32 || c >= 127:
			fmt.Fprintf(&b, "\\%03o", c)
		default:
			b.WriteByte(c)
		}
	}
	b.WriteByte('"')
	return b.String()
}

func (r repository) writeEntry(ctx context.Context, w *bufio.Writer, c candidate, sparse bool, conversion *conversionIndex) error {
	local, err := localGitPath(c.path)
	if err != nil {
		return err
	}
	path := filepath.Join(r.workTree, local)
	quoted := quotedPath(c.path)
	if c.gitlink {
		oid := c.object
		if !sparse {
			if nested, err := gitPath(ctx, path, "--show-toplevel"); err == nil && nested == path {
				if head, err := git(ctx, path, "rev-parse", "--verify", "HEAD^{commit}"); err == nil {
					oid = strings.TrimSpace(string(head))
				}
			}
		}
		_, err = fmt.Fprintf(w, "M 160000 %s %s\n", oid, quoted)
		return err
	}
	if sparse {
		size, err := git(ctx, r.workTree, "cat-file", "-s", c.object)
		if err != nil {
			return err
		}
		n, err := strconv.ParseInt(strings.TrimSpace(string(size)), 10, 64)
		if err != nil || n < 0 {
			return errors.New("invalid sparse object size")
		}
		fmt.Fprintf(w, "M %s inline %s\ndata %d\n", c.mode, quoted, n)
		blob := gitCmd(ctx, r.workTree, "cat-file", "blob", c.object)
		blob.Stdout = w
		if err := blob.Run(); err != nil {
			return err
		}
		return w.WriteByte('\n')
	}
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		dir := filepath.Dir(path)
		if real, err := filepath.EvalSymlinks(dir); err != nil || real != dir {
			return errors.New("capture path changed")
		}
		link, err := os.Readlink(path)
		if err != nil {
			return err
		}
		fmt.Fprintf(w, "M 120000 inline %s\ndata %d\n%s\n", quoted, len(link), link)
		return w.Flush()
	}
	f, err := safepath.Open(path, false)
	if err != nil {
		return err
	}
	defer f.Close()
	actual, err := f.Stat()
	if err != nil {
		return err
	}
	if !os.SameFile(info, actual) {
		return errors.New("capture file changed")
	}
	var src io.Reader = f
	size := actual.Size()
	var data []byte
	if !c.tracked {
		// Screen the exact bytes that will be written. A replacement between
		// the earlier inventory and this open must not smuggle in a secret.
		data, err = io.ReadAll(io.LimitReader(f, maxUntrackedBytes+1))
		if err != nil {
			return err
		}
		if len(data) > maxUntrackedBytes || bytes.Contains(data[:min(4096, len(data))], []byte("PRIVATE KEY-----")) {
			return errors.New("untracked capture file changed")
		}
		size = int64(len(data))
	} else if r.lineEndingsOnly && size <= 8192 {
		data = make([]byte, size)
		if _, err := io.ReadFull(f, data); err != nil {
			return err
		}
	}
	if data != nil {
		src = bytes.NewReader(data)
		// With no attributes, autocrlf can only remove CR from CRLF pairs.
		// Inspect the same bytes fast-import will receive, even on a busy checkout.
		if r.lineEndingsOnly && !bytes.Contains(data, []byte("\r\n")) {
			conversion = nil
		}
	}
	mode := "100644"
	switch {
	case r.emulateSymlinks && c.mode == "120000":
		mode = "120000"
	case r.ignoreFileMode:
		if c.mode == "100755" {
			mode = "100755"
		}
	case actual.Mode()&0100 != 0:
		mode = "100755"
	}
	if conversion != nil && mode != "120000" {
		return conversion.put(c, mode, src, size)
	}
	fmt.Fprintf(w, "M %s inline %s\ndata %d\n", mode, quoted, size)
	if _, err := io.CopyN(w, src, size); err != nil {
		return err
	}
	return w.WriteByte('\n')
}

func privateSubdir(path string) error {
	if err := os.Mkdir(path, 0700); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return errors.New("capture store is not a directory")
	}
	return nil
}

// Saves, fork copies and pruning share this lock. A parent's end capture and
// its child's start capture frequently overlap in the same Git repository.
func lockStore(ctx context.Context, base string) (*os.File, error) {
	path := filepath.Join(base, "capture.lock")
	var maintenanceSince time.Time
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	for {
		lock, err := filelock.Try(path)
		if !errors.Is(err, filelock.ErrBusy) {
			return lock, err
		}
		held, err := filelock.Held(filepath.Join(base, "maintenance.lock"))
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
		if !held {
			maintenanceSince = time.Time{}
		} else if maintenanceSince.IsZero() {
			maintenanceSince = time.Now()
		} else if time.Since(maintenanceSince) >= 250*time.Millisecond {
			return nil, filelock.ErrBusy
		}
		select {
		case <-ctx.Done():
			if errors.Is(ctx.Err(), context.DeadlineExceeded) {
				return nil, filelock.ErrBusy
			}
			return nil, ctx.Err()
		case <-time.After(15 * time.Millisecond):
		}
	}
}
