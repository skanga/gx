package workspace

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gx/internal/model"
)

func findResult(t *testing.T, w *Workspace, name, args string) string {
	t.Helper()
	ctx := context.Background()
	a, err := w.Prepare(ctx, model.Call{Name: name, Arguments: args})
	if err != nil {
		t.Fatal(err)
	}
	out, err := a.Execute(ctx)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestFindFileModes(t *testing.T) {
	w := testWorkspace(t)
	put(t, w, "src/a.go", "before\nNeedle\nafter\nneedle\n")
	put(t, w, "src/sub/b.go", "needle\n")
	put(t, w, ".gitignore", "ignored.go\n")
	put(t, w, "src/ignored.go", "needle\n")
	put(t, w, "src/binary.go", "needle\n\x00\n")
	for _, tc := range []struct{ name, args, want string }{
		{"glob_files", `{"pattern":"src/**/*.go"}`, "[glob] 3 matches for src/**/*.go\n - src/a.go\n - src/binary.go\n - src/sub/b.go\n"},
		{"glob_files", `{"pattern":"?.go","path":"src","mode":"count"}`, "[glob] count 2 matches for ?.go\n"},
		{"grep_files", `{"pattern":"NEEDLE","include":"src/**/*.go","case_insensitive":true,"mode":"count"}`, "[grep] count 3 matching lines in 2 files for NEEDLE\n"},
		{"grep_files", `{"pattern":"needle","include":"src/*.go","path":"src/a.go","context_lines":1}`, "[grep] 1 matches for needle\n   src/a.go:3- after\n - src/a.go:4: needle\n"},
		{"grep_files", `{"pattern":"needle","case_insensitive":true,"offset":1,"head_limit":1}`, "[grep] 1 matches for needle (showing 2-2 of 3)\n - src/a.go:4: needle\n... more matches available; use offset 2 to continue\n"},
		{"grep_files", `{"pattern":"needle","mode":"files_with_matches","offset":1}`, "[grep] 1 files with matches for needle (showing 2-2 of 2)\n - src/sub/b.go\n"},
	} {
		if got := findResult(t, w, tc.name, tc.args); got != tc.want {
			t.Errorf("%s: %q, want %q", tc.args, got, tc.want)
		}
	}
}

func TestFindLongLineAndCounts(t *testing.T) {
	w := testWorkspace(t)
	put(t, w, "long.md", strings.Repeat("x", (64<<10)-1)+"éneedle\n")
	got := findResult(t, w, "grep_files", `{"pattern":"xéneedle","path":"long.md"}`)
	if got != "[grep] 1 matches for xéneedle\n - long.md:1: "+strings.Repeat("x", 2000)+"...\n" {
		t.Fatalf("long line: %q", got)
	}
	put(t, w, "count.txt", strings.Repeat("x\n", 2001))
	if got := findResult(t, w, "grep_files", `{"pattern":"x","path":"count.txt","mode":"count"}`); got != "[grep] count 2001 matching lines in 1 files for x\n" {
		t.Fatal(got)
	}
}

func TestFindFileAliases(t *testing.T) {
	w := testWorkspace(t)
	put(t, w, "target.txt", "one\nneedle\nthree\n")
	if err := os.Symlink("target.txt", filepath.Join(w.Root, "alias.txt")); err != nil {
		t.Skip(err)
	}
	if got := findResult(t, w, "grep_files", `{"pattern":"needle","include":"alias.txt","context_lines":1}`); got != "[grep] 1 matches for needle\n   alias.txt:1- one\n - alias.txt:2: needle\n   alias.txt:3- three\n" {
		t.Fatal(got)
	}
	if err := os.WriteFile(w.authPath, []byte("credential"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(w.authPath, filepath.Join(w.Root, "private.txt")); err != nil {
		t.Skip(err)
	}
	for _, tool := range []string{"glob_files", "grep_files"} {
		pattern := "private.txt"
		if tool == "grep_files" {
			pattern = "credential"
		}
		if got := findResult(t, w, tool, `{"pattern":"`+pattern+`","mode":"count"}`); !strings.Contains(got, "count 0 ") {
			t.Fatal(got)
		}
	}
}
