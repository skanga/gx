package capture

import (
	"context"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"time"

	"gx/internal/filelock"
)

type SessionCopy struct{ From, To string }

// CopyForkRefs pins each source worktree's current capture under the new
// session ID. Git commits are immutable, so both sessions share the objects.
func CopyForkRefs(parent context.Context, profile string, copies []SessionCopy) {
	root := filepath.Join(profile, "captures")
	info, err := os.Lstat(root)
	if err != nil || !info.IsDir() {
		return
	}
	dirs, err := os.ReadDir(root)
	if err != nil {
		return
	}
	for _, pair := range copies {
		if parent.Err() != nil {
			return
		}
		if pair.From == "" || pair.To == "" || pair.From == pair.To {
			continue
		}
		ctx, cancel := context.WithTimeout(parent, 2*time.Second)
		for _, dir := range dirs {
			if ctx.Err() != nil {
				break
			}
			if !dir.IsDir() || !validCaptureKey(dir.Name()) {
				continue
			}
			base := filepath.Join(root, dir.Name())
			store := filepath.Join(base, "store.git")
			info, err := os.Lstat(store)
			if err != nil || !info.IsDir() {
				continue
			}
			copyStoreRefs(ctx, store, pair)
		}
		cancel()
	}
}

func validCaptureKey(key string) bool {
	if len(key) != 32 || strings.ToLower(key) != key {
		return false
	}
	_, err := hex.DecodeString(key)
	return err == nil
}

func copyStoreRefs(ctx context.Context, store string, pair SessionCopy) {
	lockPath := filepath.Join(filepath.Dir(store), "capture.lock")
	for {
		lock, err := filelock.Try(lockPath)
		if err == nil {
			defer lock.Close()
			break
		}
		if !errors.Is(err, filelock.ErrBusy) {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(15 * time.Millisecond):
		}
	}
	from := "refs/gx/sessions/" + captureKey(pair.From) + "/"
	to := "refs/gx/sessions/" + captureKey(pair.To) + "/"
	rows, err := git(ctx, store, "--git-dir=.", "for-each-ref", "--format=%(refname) %(objectname)", from)
	if err != nil {
		return
	}
	for _, row := range strings.Split(strings.TrimSpace(string(rows)), "\n") {
		ref, oid, ok := strings.Cut(row, " ")
		key, match := strings.CutPrefix(ref, from)
		if !ok || !match || !validCaptureKey(key) {
			continue
		}
		// An empty old object name creates a missing ref. A fork that has
		// begun capturing on its own always keeps its newer ref.
		_, _ = git(ctx, store, "--git-dir=.", "update-ref", "--no-deref", to+key, oid, "")
	}
}
