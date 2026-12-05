package attachment

import (
	"os"
	"path/filepath"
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
	if err = f.Truncate(maxSourceImage + 1); err != nil {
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
