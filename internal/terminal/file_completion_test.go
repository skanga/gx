package terminal

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestExplicitPathSelectionRechecksKind(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "example.txt")
	if err := os.WriteFile(path, nil, 0600); err != nil {
		t.Fatal(err)
	}
	var c composer
	c.set("See (@./ex next")
	c.cursor = len([]rune("See (@./ex"))
	q, ok := explicitFileQuery(c.text, c.cursor, root)
	if !ok {
		t.Fatal("missing mention at cursor")
	}
	p := &filePicker{query: q}
	p.matches = listFileMatches(fileJob{context.Background(), p}).matches
	if len(p.matches) != 1 || p.matches[0].path != "./example.txt" {
		t.Fatal(p.matches)
	}
	c.files = p
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(path, 0700); err != nil {
		t.Fatal(err)
	}
	handled, refresh := c.fileKey('\t')
	if !handled || !refresh || string(c.text) != "See (@./ex next" {
		t.Fatal(string(c.text), handled, refresh)
	}
	p.matches = listFileMatches(fileJob{context.Background(), p}).matches
	handled, refresh = c.fileKey('\t')
	if !handled || !refresh || string(c.text) != "See (@./example.txt/ next" {
		t.Fatal(string(c.text), handled, refresh)
	}
}

func TestExplicitHomeFuzzyFilename(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	if err := os.Mkdir(filepath.Join(home, "Desktop"), 0700); err != nil {
		t.Fatal(err)
	}
	for _, prefix := range []string{"~/ktop", "~/dsktp"} {
		text := []rune("Review @" + prefix)
		q, ok := explicitFileQuery(text, len(text), t.TempDir())
		if !ok {
			t.Fatal(prefix)
		}
		r := listFileMatches(fileJob{context.Background(), &filePicker{query: q}})
		if len(r.matches) != 1 || r.matches[0].path != "~/Desktop/" {
			t.Fatal(r)
		}
	}
}
