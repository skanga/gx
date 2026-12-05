package terminal

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPendingImages(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "a b.bin"), []byte("GIF89a"), 0600); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	term := Terminal{Repo: root, Out: &out}
	term.command(`/image "a b.bin"`)
	term.command("/images")
	if len(term.images) != 1 || !strings.Contains(out.String(), "a b.bin (image/gif)") {
		t.Fatal(out.String())
	}
	term.command("/image missing")
	if len(term.images) != 1 {
		t.Fatal("failed attachment changed the draft")
	}
	term.command("/images clear")
	if len(term.images) != 0 {
		t.Fatal("clear retained attachments")
	}
}
