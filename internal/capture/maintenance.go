package capture

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"gx/internal/filelock"
)

// SessionLease names a gx session and its process lock. Holding the lock for
// the entire eviction keeps a concurrent resume from opening it halfway.
type SessionLease struct {
	ID, Lock string
	Exists   bool
}
type storeRef struct{ store, name, oid string }
type victim struct {
	key    string
	refs   []storeRef
	latest int64
	leases []SessionLease
	exists bool
}

func Maintain(ctx context.Context, profile, current string, sessions func() ([]SessionLease, error)) error {
	return maintain(ctx, profile, current, budgetBytes, 4<<30, sessions)
}

func maintain(ctx context.Context, profile, current string, budget, target uint64, sessions func() ([]SessionLease, error)) error {
	profile, err := filepath.EvalSymlinks(profile)
	if err != nil {
		return err
	}
	root := filepath.Join(profile, "captures")
	info, err := os.Lstat(root)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return errors.New("invalid captures directory")
	}
	lock, err := filelock.Try(filepath.Join(root, "maintenance.lock"))
	if err != nil {
		return err
	}
	defer lock.Close()
	stamp := filepath.Join(root, "last-maintenance")
	if info, err := os.Lstat(stamp); err == nil && info.Mode().IsRegular() {
		age := time.Since(info.ModTime())
		if age >= 0 && age < 10*time.Minute {
			return nil
		}
	}
	used, _, err := measureProfile(ctx, root)
	if err != nil {
		return err
	}
	over := used > budget
	byKey := map[string]*victim{}
	dirs, err := os.ReadDir(root)
	if err != nil {
		return err
	}
	for _, d := range dirs {
		if !d.IsDir() || !validCaptureKey(d.Name()) {
			continue
		}
		base := filepath.Join(root, d.Name())
		store := filepath.Join(base, "store.git")
		info, err := os.Lstat(store)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		if !info.IsDir() {
			continue
		}
		if err := prepareStore(ctx, store); err != nil {
			return err
		}
		if !over {
			continue
		}
		out, err := git(ctx, store, "--git-dir=.", "for-each-ref", "--format=%(refname) %(objectname) %(committerdate:unix)", "refs/gx/sessions/")
		if err != nil {
			return err
		}
		for _, line := range strings.Split(string(out), "\n") {
			f := strings.Fields(line)
			if len(f) != 3 {
				continue
			}
			key, worktree, ok := strings.Cut(strings.TrimPrefix(f[0], "refs/gx/sessions/"), "/")
			when, err := strconv.ParseInt(f[2], 10, 64)
			if !ok || !validCaptureKey(key) || !validCaptureKey(worktree) || key == captureKey(current) || err != nil {
				continue
			}
			v := byKey[key]
			if v == nil {
				v = &victim{key: key}
				byKey[key] = v
			}
			v.latest = max(v.latest, when)
			v.refs = append(v.refs, storeRef{store, f[0], f[1]})
		}
	}
	if !over {
		return nil
	}
	leases, err := sessions()
	if err != nil {
		return err
	}
	for _, l := range leases {
		if v := byKey[captureKey(l.ID)]; v != nil {
			v.leases = append(v.leases, l)
			v.exists = v.exists || l.Exists
		}
	}
	order := make([]*victim, 0, len(byKey))
	for _, v := range byKey {
		order = append(order, v)
	}
	slices.SortFunc(order, func(a, b *victim) int {
		if a.exists != b.exists {
			if a.exists {
				return 1
			}
			return -1
		}
		if a.latest != b.latest {
			return cmp.Compare(a.latest, b.latest)
		}
		return cmp.Compare(a.key, b.key)
	})
	for _, v := range order {
		if err := checkBudget(ctx, root, target); !errors.Is(err, errBudget) {
			if err != nil {
				return err
			}
			break
		}
		if err := evict(ctx, root, v); err != nil && !errors.Is(err, filelock.ErrBusy) {
			return err
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	f, err := os.CreateTemp(root, "maintenance-time-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(f.Name(), stamp)
}

// Maintenance may delete unreachable objects. Only operate on a private
// bare store whose object and ref directories are physically contained here.
func verifyPruneStore(ctx context.Context, store string) error {
	real, err := filepath.EvalSymlinks(store)
	if err != nil {
		return err
	}
	if real != store {
		return errors.New("redirected capture store")
	}
	err = filepath.WalkDir(store, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if !d.IsDir() && !d.Type().IsRegular() {
			return errors.New("unexpected entry in capture store")
		}
		switch filepath.ToSlash(strings.TrimPrefix(path, store+string(filepath.Separator))) {
		case "commondir", "objects/info/alternates", "objects/info/http-alternates":
			return errors.New("redirected capture objects")
		}
		return nil
	})
	if err != nil {
		return err
	}
	keys, err := git(ctx, store, "config", "--file", "config", "--no-includes", "--name-only", "--list")
	if err != nil {
		return err
	}
	for _, key := range strings.Fields(string(keys)) {
		switch key {
		case "core.repositoryformatversion", "core.bare", "core.filemode", "core.ignorecase", "core.symlinks", "core.precomposeunicode", "extensions.objectformat":
		default:
			return errors.New("unexpected capture store configuration")
		}
	}
	bare, err := git(ctx, store, "--git-dir=.", "rev-parse", "--is-bare-repository")
	if err != nil {
		return err
	}
	if strings.TrimSpace(string(bare)) != "true" {
		return errors.New("capture store is not bare")
	}
	return nil
}

// While maintenance holds the capture lock, identify its owner so a turn
// can stop waiting promptly even if repacking takes minutes.
func lockForMaintenance(base string) (func(), error) {
	capture, err := filelock.Try(filepath.Join(base, "capture.lock"))
	if err != nil {
		return nil, err
	}
	owner, err := filelock.Try(filepath.Join(base, "maintenance.lock"))
	if err != nil {
		capture.Close()
		return nil, err
	}
	return func() { owner.Close(); capture.Close() }, nil
}

func prepareStore(ctx context.Context, store string) error {
	base := filepath.Dir(store)
	release, err := lockForMaintenance(base)
	if errors.Is(err, filelock.ErrBusy) {
		return nil
	}
	if err != nil {
		return err
	}
	defer release()
	if err := os.RemoveAll(filepath.Join(base, conversionScratch)); err != nil {
		return err
	}
	if err := verifyPruneStore(ctx, store); err != nil {
		return err
	}
	marker := filepath.Join(base, "prune.pending")
	if _, err := os.Lstat(marker); err == nil {
		return prune(ctx, store)
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	out, err := git(ctx, store, "--git-dir=.", "count-objects", "-v")
	if err != nil {
		return err
	}
	first, _, _ := strings.Cut(string(out), "\n")
	count, err := strconv.Atoi(strings.TrimPrefix(first, "count: "))
	if err != nil {
		return err
	}
	if count >= 1024 {
		_, err = git(ctx, store, "--git-dir=.", "repack", "-a", "-d", "-k")
	}
	return err
}

func prune(ctx context.Context, store string) error {
	for _, args := range [][]string{{"reflog", "expire", "--expire=now", "--expire-unreachable=now", "--all"}, {"repack", "-A", "-d"}, {"prune", "--expire=now"}} {
		if _, err := git(ctx, store, append([]string{"--git-dir=."}, args...)...); err != nil {
			return err
		}
	}
	return os.Remove(filepath.Join(filepath.Dir(store), "prune.pending"))
}

func journal(root string, line map[string]any) error {
	path := filepath.Join(root, "evictions.jsonl")
	info, err := os.Lstat(path)
	if err == nil {
		if !info.Mode().IsRegular() {
			return errors.New("invalid capture journal")
		}
		if info.Size() > 1<<20 {
			if err := os.Rename(path, path+".1"); err != nil {
				return err
			}
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	err = json.NewEncoder(f).Encode(line)
	if err == nil {
		err = f.Sync()
	}
	return errors.Join(err, f.Close(), filelock.SyncDir(root))
}

func evict(ctx context.Context, root string, v *victim) error {
	for _, l := range v.leases {
		lock, err := filelock.Try(l.Lock)
		if err != nil {
			return err
		}
		defer lock.Close()
	}
	var stores []string
	for _, r := range v.refs {
		if slices.Contains(stores, r.store) {
			continue
		}
		release, err := lockForMaintenance(filepath.Dir(r.store))
		if err != nil {
			return err
		}
		defer release()
		if err := verifyPruneStore(ctx, r.store); err != nil {
			return err
		}
		stores = append(stores, r.store)
	}
	marked := map[string]bool{}
	for _, store := range stores {
		marker := filepath.Join(filepath.Dir(store), "prune.pending")
		f, err := os.OpenFile(marker, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if errors.Is(err, os.ErrExist) {
			continue
		}
		if err != nil {
			return err
		}
		marked[store] = true
		if err = errors.Join(f.Sync(), f.Close(), filelock.SyncDir(filepath.Dir(store))); err != nil {
			return err
		}
	}
	reason := "orphan"
	if v.exists {
		reason = "budget"
	}
	line := map[string]any{"v": 1, "at_ms": time.Now().UnixMilli(), "session_key": v.key, "reason": reason, "phase": "intent", "refs": len(v.refs)}
	if err := journal(root, line); err != nil {
		return err
	}
	kept, failed, removed := 0, 0, 0
	changed := map[string]bool{}
	for _, r := range v.refs {
		_, err := git(ctx, r.store, "--git-dir=.", "update-ref", "--no-deref", "-d", r.name, r.oid)
		if err == nil {
			removed++
			changed[r.store] = true
			continue
		}
		out, err := git(ctx, r.store, "--git-dir=.", "for-each-ref", "--format=%(objectname)", r.name)
		if err == nil && strings.TrimSpace(string(out)) != r.oid {
			kept++
		} else {
			failed++
		}
	}
	line["phase"], line["refs"], line["kept"], line["failed"] = "done", removed, kept, failed
	if err := journal(root, line); err != nil {
		return err
	}
	for _, store := range stores {
		if !changed[store] {
			if marked[store] {
				if err := os.Remove(filepath.Join(filepath.Dir(store), "prune.pending")); err != nil {
					return err
				}
			}
			continue
		}
		if err := prune(ctx, store); err != nil {
			return err
		}
	}
	if failed > 0 {
		return errors.New("could not evict every capture ref")
	}
	return nil
}
