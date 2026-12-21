package safepath

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/windows"
)

func TestOpenWindowsShortDirectoryName(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "Directory with a long name")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	path, err := windows.UTF16PtrFromString(dir)
	if err != nil {
		t.Fatal(err)
	}
	buf := make([]uint16, windows.MAX_LONG_PATH)
	n, err := windows.GetShortPathName(path, &buf[0], uint32(len(buf)))
	if err != nil {
		t.Fatal(err)
	}
	short := windows.UTF16ToString(buf[:n])
	if !strings.Contains(short, "~") {
		t.Skip("volume did not generate a DOS short name")
	}
	if err := os.WriteFile(filepath.Join(dir, "fixture"), []byte("data"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		path      string
		directory bool
	}{{short, true}, {filepath.Join(short, "fixture"), false}} {
		f, err := Open(test.path, test.directory)
		if err != nil {
			t.Fatal(err)
		}
		f.Close()
	}
	link := filepath.Join(dir, "alias")
	if err := os.Symlink(filepath.Join(dir, "fixture"), link); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	if f, err := Open(filepath.Join(short, "alias"), false); err == nil {
		f.Close()
		t.Fatal("opened a redirected file through a short directory name")
	}
}
