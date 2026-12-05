package terminal

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gx/internal/model"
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

func TestClipboardImageEdits(t *testing.T) {
	var c composer
	img := model.Image{Name: "pixel.png", MediaType: "image/png", Base64: "cG5n"}
	c.insertImage(&img)
	c.insertPaste(" literal [Image #1]", false)
	if got := c.expandedDraft(); got != "[Image #2] literal [Image #1]" {
		t.Fatal(got)
	}
	c.edit(home)
	c.edit(del)
	if len(c.draftImages()) != 0 || c.expandedDraft() != " literal [Image #1]" {
		t.Fatal(c.expandedDraft())
	}
	c.edit(31)
	if got := c.draftImages(); len(got) != 1 || got[0] != img {
		t.Fatal(got)
	}
	c.edit(end)
	c.edit(21)
	c.edit(25)
	c.edit(25)
	if got := c.expandedDraft(); got != "[Image #2] literal [Image #1][Image #3] literal [Image #1]" {
		t.Fatal(got)
	}
	if got := c.draftImages(); len(got) != 2 || got[0] != img || got[1] != img {
		t.Fatal(got)
	}
	c.remember(c.expandedDraft())
	c.edit(up)
	if got := c.expandedDraft(); got != "[Image #4] literal [Image #1][Image #5] literal [Image #1]" {
		t.Fatal(got)
	}
	if len(c.draftImages()) != 2 {
		t.Fatal("history lost image attachments")
	}
}
