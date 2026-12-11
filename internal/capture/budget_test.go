package capture

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestProfileBudget(t *testing.T) {
	root := t.TempDir()
	ctx := context.Background()
	for _, name := range []string{"a", "b"} {
		if err := os.WriteFile(filepath.Join(root, name), []byte("1"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := checkBudget(ctx, root, 8192); err != nil {
		t.Fatal(err)
	}
	if err := checkBudget(ctx, root, 8191); !errors.Is(err, errBudget) {
		t.Fatal(err)
	}
}

func TestReuseMeasuredStore(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	key := captureKey("repo")
	base := filepath.Join(root, key)
	objects := filepath.Join(base, "store.git", "objects")
	pack := filepath.Join(objects, "pack")
	if err := os.MkdirAll(pack, 0700); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-time.Minute)
	for _, d := range []string{pack, objects} {
		if err := os.Chtimes(d, old, old); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, err := measureProfile(context.Background(), root); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "usage")
	cached := readUsage(path, time.Now())
	if len(cached) != 1 || cached[key].fingerprint == 0 {
		t.Fatal(cached)
	}
	if _, _, err := measureProfile(context.Background(), root); err != nil {
		t.Fatal(err)
	}
	if readUsage(path, time.Now())[key] != cached[key] {
		t.Fatal("unchanged store remeasured")
	}
	if err := os.WriteFile(filepath.Join(pack, "new.pack"), []byte("a"), 0600); err != nil {
		t.Fatal(err)
	}
	// Model a filesystem that has yet to update the parent timestamp.
	if err := os.Chtimes(pack, old, old); err != nil {
		t.Fatal(err)
	}
	if _, _, err := measureProfile(context.Background(), root); err != nil {
		t.Fatal(err)
	}
	if got := readUsage(path, time.Now())[key]; got.bytes != 4096 || got.fingerprint != 0 {
		t.Fatal(got)
	}
}

func TestCaptureUsageAfterLFSWrite(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	base := filepath.Join(root, captureKey("lfs"))
	objects := filepath.Join(base, "store.git", "objects")
	if err := os.MkdirAll(objects, 0700); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-time.Minute)
	if err := os.Chtimes(objects, old, old); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if _, _, err := measureProfile(ctx, root); err != nil {
		t.Fatal(err)
	}
	lfs := filepath.Join(base, "store.git", "lfs", "objects")
	if err := os.MkdirAll(lfs, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(lfs, "content"), []byte("abc"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := measureProfile(ctx, root); err != nil {
		t.Fatal(err)
	}
	if got := readUsage(filepath.Join(root, "usage"), time.Now())[captureKey("lfs")]; got.bytes != 4096 {
		t.Fatal(got)
	}
}
