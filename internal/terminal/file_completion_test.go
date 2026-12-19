package terminal

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"gx/internal/syntax"
	"gx/internal/workspace"
)

func TestFileCompletionReplacementBounds(t *testing.T) {
	root := t.TempDir()
	for _, tc := range []struct {
		before, after, path, replaced string
		active                        bool
	}{
		{`read @"./a\"b`, `.png" suffix`, `./a"b`, `@"./a\"b.png"`, true},
		{`read @"./a`, "\nnext line\"", "./a", `@"./a`, true},
		{`read @"./a`, "\\\nnext line\"", "./a", `@"./a`, true},
		{`@"photo`, `.png"other.png`, "", "", false},
		{`@"`, `"`, "", "", false},
		{`@"dé`, `jà", next`, "dé", `@"déjà"`, true},
		{"read @file\u00a0name", "", "file\u00a0name", "@file\u00a0name", true},
		{`@"first"bad @later`, "", "later", "@later", true},
		{`before @`, `"late"`, "", "", false},
	} {
		draft := []rune(tc.before + tc.after)
		q, ok := composerFileQuery(draft, len([]rune(tc.before)), root)
		if ok != tc.active || ok && (q.prefix+q.name != tc.path || string(draft[q.start:q.end]) != tc.replaced) {
			t.Errorf("%q|%q: active=%v, query=%+v", tc.before, tc.after, ok, q)
		}
	}
}

func TestCommandFilePickerOwnership(t *testing.T) {
	root := t.TempDir()
	for _, tc := range []struct {
		draft string
		want  bool
	}{
		{"/review @src/main.go", true},
		{"/mcpx @src/main.go", true},
		{"explain /mcp @src/main.go", true},
		{"/MODEL @src/main.go", true},
		{" \t/mcp\tadd memory npx @scope/pkg", false},
		{"\n/mcp add memory npx @scope/pkg", false},
		{"/hooks test @scope/pkg", false},
		{"/hook test @scope/pkg", false},
		{"/copy @file", false},
		{"/effort @file", false},
		{"/model @provider", false},
		{"/login @provider", false},
		{"/provider @vercel", false},
	} {
		draft := []rune(tc.draft)
		for _, cursor := range []int{len(draft), len(draft) - 1} {
			_, got := composerFileQuery(draft, cursor, root)
			if got != tc.want {
				t.Errorf("file picker for %q at %d = %v, want %v", tc.draft, cursor, got, tc.want)
			}
		}
	}
}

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
	if !handled || refresh || p.selected != -1 || string(c.text) != "See (@./ex next" {
		t.Fatal(string(c.text), handled, refresh)
	}
	p.matches = listFileMatches(fileJob{context.Background(), p}).matches
	c.files = p
	c.fileKey(down)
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
			catalog.build()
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

func TestFilePickerRefreshKeepsRowsAndRejectsLateReplies(t *testing.T) {
	root := t.TempDir()
	extra := t.TempDir()
	for _, name := range []string{"alpha.go", "alpha.txt"} {
		if err := os.WriteFile(filepath.Join(extra, name), nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	w := &workspace.Workspace{Root: root, AdditionalDirectories: []string{extra}}
	files := newFileCompletions(nil, false)
	defer files.close()
	var c composer
	c.set("@a")
	files.update(&c, w)
	first := files.scanning
	c.edit('l')
	files.update(&c, w)
	if files.scanning != first || files.sendJob != nil {
		t.Fatal("typing restarted the scan or searched an incomplete index")
	}
	if !first.build() {
		t.Fatal("scan canceled")
	}
	files.adopt(&c, first)
	initial := listFileMatches(files.pending)
	if !files.apply(c.files, initial) || len(c.files.matches) != 2 {
		t.Fatal(c.files.matches)
	}

	files.stopJob()
	c.set("@al")
	if err := os.Remove(filepath.Join(extra, "alpha.go")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(extra, "al.go"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	files.update(&c, w)
	if len(c.files.matches) != 2 || files.sendScan == nil || files.sendJob != nil {
		t.Fatal("cached rows should be visible while refreshing")
	}
	handled, refresh := c.fileKey('\t')
	if !handled || refresh || c.files.selected != -1 || string(c.text) != "@al" {
		t.Fatal("stale cached match inserted", string(c.text))
	}
	files.retry(&c)
	c.fileKey(up)
	chosen := c.files.matches[c.files.selected].path
	replacement := files.scanning
	if !replacement.build() {
		t.Fatal("scan canceled")
	}
	oldPicker := c.files
	files.adopt(&c, replacement)
	if len(c.files.matches) != 2 || c.files.matches[c.files.selected].path != chosen {
		t.Fatal("replacement cleared visible selection")
	}
	if files.apply(c.files, fileResult{picker: oldPicker}) {
		t.Fatal("adopted obsolete reply")
	}
	files.apply(c.files, listFileMatches(files.pending))
	if len(c.files.matches) != 2 || !strings.HasSuffix(c.files.matches[0].path, "/al.go") || c.files.matches[c.files.selected].path != chosen {
		t.Fatal("wrong refreshed rows", c.files.matches)
	}

	files.stopJob()
	c.set("@al")
	w.AdditionalDirectories = nil
	files.update(&c, w)
	if len(c.files.matches) != 0 || files.loaded != nil {
		t.Fatal("previous scope leaked into current picker")
	}
}

func TestStartupCatalogRefreshesOnFirstMention(t *testing.T) {
	for _, duringScan := range []bool{false, true} {
		name := "after startup"
		if duringScan {
			name = "during startup"
		}
		t.Run(name, func(t *testing.T) {
			w := &workspace.Workspace{Root: t.TempDir()}
			f := newFileCompletions(nil, false)
			defer f.close()
			var c composer
			if !f.ensureScope(w) || f.sendScan == nil {
				t.Fatal("startup did not queue a scan")
			}
			startup := f.scanning
			f.sendScan = nil // The scanner accepted the job.
			if !startup.build() {
				t.Fatal("startup canceled")
			}
			if !duringScan {
				f.adopt(&c, startup)
				if f.loaded != startup || f.sendJob != nil {
					t.Fatal("idle adoption opened a picker")
				}
			}
			if err := os.WriteFile(filepath.Join(w.Root, "late-file.txt"), nil, 0600); err != nil {
				t.Fatal(err)
			}
			c.set("@late")
			f.update(&c, w)
			c.edit('-')
			f.update(&c, w)
			if duringScan {
				if !f.rescan || f.scanning != startup {
					t.Fatal("first mention replaced unfinished scan")
				}
				f.adopt(&c, startup)
			}
			if c.files.catalog != startup || f.sendScan == nil {
				t.Fatal("first mention needs both the startup catalog and a refresh")
			}
			replacement := f.scanning
			if !replacement.build() {
				t.Fatal("refresh canceled")
			}
			f.adopt(&c, replacement)
			if f.sendScan != nil || !f.apply(c.files, listFileMatches(f.pending)) || len(c.files.matches) != 1 || c.files.matches[0].path != "late-file.txt" {
				t.Fatal(c.files)
			}
		})
	}
}

func TestUnavailableWorkspaceIndexCanRetry(t *testing.T) {
	w := &workspace.Workspace{Root: filepath.Join(t.TempDir(), "project")}
	files := newFileCompletions(nil, false)
	defer files.close()
	var c composer
	c.set("@project")
	files.update(&c, w)
	refresh := func() {
		scan := files.scanning
		if !scan.build() {
			t.Fatal("scan canceled")
		}
		files.adopt(&c, scan)
		files.apply(c.files, listFileMatches(files.pending))
	}
	refresh()
	if c.files.status != filesUnavailable {
		t.Fatal(c.files.status)
	}
	if handled, _ := c.fileKey('\r'); !handled {
		t.Fatal("submitted while index unavailable")
	}
	if err := os.Mkdir(w.Root, 0700); err != nil {
		t.Fatal(err)
	}
	if handled, retry := c.fileKey('\t'); !handled || !retry {
		t.Fatal("Tab did not retry")
	}
	files.retry(&c)
	refresh()
	if handled, _ := c.fileKey('\r'); handled {
		t.Fatal("an available, empty index should allow submission")
	}
}

func TestFileSelectionRestoresThemeAfterHighlightedMatch(t *testing.T) {
	palette, ok := syntax.ParsePalette([]byte(`{"colors":{"approval_button_inactive":{"fg":"#abcdef","bg":"#123456"},"dim":"#987654"}}`), true)
	if !ok {
		t.Fatal("invalid fixture theme")
	}
	picker := filePicker{matches: []fileMatch{{path: "older"}, {path: "new-file", spans: []highlightSpan{{0, 3}}}}, selected: 1}
	const open = "\x1b[38;2;171;205;239;48;2;18;52;86m"
	rows := picker.rows(8, 2, palette)
	want := open + "❯ \x1b[1mnew\x1b[0m" + open + "-fi\x1b[39m\x1b[49m"
	if !slices.Equal(rows, []string{"\x1b[38;2;152;118;84m  older\x1b[39m", want}) {
		t.Fatalf("rows = %q", rows)
	}
}
