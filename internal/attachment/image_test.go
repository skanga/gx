package attachment

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestInvalidImages(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "fake.png"), []byte("plain text"), 0600); err != nil {
		t.Fatal(err)
	}
	f, err := os.Create(filepath.Join(root, "large"))
	if err != nil {
		t.Fatal(err)
	}
	if err = f.Truncate(MaxImageBytes + 1); err != nil {
		t.Fatal(err)
	}
	f.Close()
	for name, kind := range map[string]string{"large": "ImageTooLarge", "fake.png": "UnsupportedImageType", "missing": "FileNotFound"} {
		images, err := LoadImages(root, []string{name})
		if images != nil || err == nil || !strings.HasPrefix(err.Error(), kind+":") {
			t.Fatal(name, images, err)
		}
	}
}

func TestAttachmentPathFailures(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "file"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	cases := map[string]string{"": "InvalidPath", "  ": "InvalidPath", `""`: "InvalidPath", ".": "NotRegularFile", "file": "UnsupportedImageType", "missing": "FileNotFound", "\u00a0": "FileNotFound"}
	if runtime.GOOS != "windows" {
		cases["file/nested"] = "NotDir"
		cases[strings.Repeat("x", 300)] = "NameTooLong"
		if err := os.Symlink("loop", filepath.Join(root, "loop")); err == nil {
			cases["loop"] = "SymLinkLoop"
		}
	}
	for path, code := range cases {
		images, err := LoadImages(root, []string{path})
		if images != nil || err == nil || err.Error() != code+": "+path {
			t.Errorf("%q: %v, want %s", path, err, code)
		}
	}
}
