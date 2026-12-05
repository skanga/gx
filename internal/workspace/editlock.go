package workspace

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"gx/internal/filelock"
)

// These files keep a stable inode across independent sessions. Removing a
// lock file while a process holds it would let a second writer lock a new inode.
func lockEdit(ctx context.Context, target string) (*os.File, error) {
	dir, err := lockDirectory()
	if err != nil {
		return nil, err
	}
	if runtime.GOOS == "windows" || runtime.GOOS == "darwin" {
		target = strings.ToLower(target)
	}
	name := fmt.Sprintf("%x.lock", sha256.Sum256([]byte(target)))
	path := filepath.Join(dir, name)
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		f, err := filelock.Try(path)
		if !errors.Is(err, filelock.ErrBusy) {
			return f, err
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(15 * time.Millisecond):
		}
	}
}
