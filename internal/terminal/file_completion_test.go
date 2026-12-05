package terminal

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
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
	q, ok := composerFileQuery(c.text, c.cursor, root)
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
	c.files = p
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
		q, ok := composerFileQuery(text, len(text), t.TempDir())
		if !ok {
			t.Fatal(prefix)
		}
		r := listFileMatches(fileJob{context.Background(), &filePicker{query: q}})
		if len(r.matches) != 1 || r.matches[0].path != "~/Desktop/" {
			t.Fatal(r)
		}
	}
}

func TestCatalogRespectsIgnoreRulesAndDirectoryBoundaries(t *testing.T) {
	for _, useGit := range []bool{false, true} {
		name := "plain"
		if useGit {
			name = "git"
		}
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			git := func(args ...string) {
				cmd := exec.Command("git", args...)
				cmd.Dir = root
				if out, err := cmd.CombinedOutput(); err != nil {
					t.Fatalf("%v: %s", err, out)
				}
			}
			if useGit {
				git("init", "-q")
			}
			for _, p := range []string{"nested/deep", ".hidden", "ignored-only", "empty", "build", "module/.git"} {
				if err := os.MkdirAll(filepath.Join(root, p), 0700); err != nil {
					t.Fatal(err)
				}
			}
			files := map[string]string{".gitignore": "*.log\n**/drop.txt\n!.hidden/keep.log\n", "nested/deep/main.go": "", "nested/deep/drop.txt": "", "nested/.gitignore": "local.txt\n", "nested/local.txt": "", "ignored-only/x.log": "", ".hidden/keep.log": "", "module/private.txt": "", "build/keep.log": ""}
			for p, s := range files {
				if err := os.WriteFile(filepath.Join(root, p), []byte(s), 0600); err != nil {
					t.Fatal(err)
				}
			}
			if useGit {
				git("add", "-f", "build/keep.log")
			}
			catalog := &fileCatalog{ctx: context.Background(), roots: []string{root, filepath.Join(root, "nested")}}
			result := catalog.search(fileJob{context.Background(), &filePicker{}})
			var names []string
			for _, m := range result.matches {
				names = append(names, m.path)
			}
			for _, want := range []string{"nested/deep/main.go", "nested/deep/", "empty/", ".hidden/keep.log", "module/"} {
				if !slices.Contains(names, want) {
					t.Errorf("missing %q in %v", want, names)
				}
			}
			for _, unwanted := range []string{"ignored-only/", ".git/", "nested/deep/drop.txt", "nested/local.txt", "module/private.txt"} {
				if slices.Contains(names, unwanted) {
					t.Errorf("unexpected %q in %v", unwanted, names)
				}
			}
			if slices.Contains(names, "build/keep.log") != useGit {
				t.Errorf("wrong tracked membership: %v", names)
			}
			for _, name := range names {
				if strings.HasPrefix(name, filepath.ToSlash(root)+"/nested/deep/main") {
					t.Fatalf("duplicate from overlapping root: %s", name)
				}
			}
		})
	}
}

func TestIndexFinishesWhenTypingSupersedesFirstQuery(t *testing.T) {
	root := t.TempDir()
	first := filepath.Join(root, "main.go")
	if err := os.WriteFile(first, nil, 0600); err != nil {
		t.Fatal(err)
	}
	catalog := &fileCatalog{ctx: context.Background(), roots: []string{root}}
	old, stop := context.WithCancel(context.Background())
	stop()
	picker := &filePicker{catalog: catalog, query: fileQuery{name: "m"}}
	catalog.search(fileJob{old, picker})
	if !catalog.ready {
		t.Fatal("superseded query discarded the shared index")
	}
	if err := os.Remove(first); err != nil {
		t.Fatal(err)
	}
	picker = &filePicker{catalog: catalog, query: fileQuery{name: "main"}}
	r := catalog.search(fileJob{context.Background(), picker})
	if len(r.matches) != 1 {
		t.Fatal(r.matches)
	}
	picker.matches = r.matches
	c := composer{files: picker}
	handled, refresh := c.fileKey('\t')
	if !handled || !refresh || c.files != nil {
		t.Fatal("stale selection must acquire a fresh index")
	}
}
