package safepath

import (
	"os"
	"path/filepath"
	"testing"
)

func TestSystemTempPathRetainsNoFollowChecks(t *testing.T) {
	dir, err := os.MkdirTemp("/tmp", "gx-path-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	file := filepath.Join(dir, "record")
	if err := os.WriteFile(file, []byte("record"), 0600); err != nil {
		t.Fatal(err)
	}
	f, err := OpenSessionFile(file)
	if err != nil {
		t.Fatal(err)
	}
	f.Close()
	for _, target := range []string{file, dir} {
		link := filepath.Join(dir, "link-"+filepath.Base(target))
		if err := os.Symlink(target, link); err != nil {
			t.Fatal(err)
		}
		if target == dir {
			link = filepath.Join(link, "record")
		}
		if f, err := OpenSessionFile(link); err == nil {
			f.Close()
			t.Fatalf("opened record through symlink at %s", link)
		}
	}
}
