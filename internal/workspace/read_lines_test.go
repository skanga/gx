package workspace

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"unicode/utf8"

	"gx/internal/model"
)

func TestNumberedFileReads(t *testing.T) {
	w := testWorkspace(t)
	for _, tc := range []struct {
		name, text   string
		start, count int
		body         string
		full         bool
	}{
		{"middle", "one\ntwo\nthree\n", 2, 2, "2\ttwo\n3\tthree\n... [showing 2 of 3 lines; use start_line/line_count to read more.]\n", false},
		{"defaults", "one\ntwo\n", 0, 0, "1\tone\n2\ttwo\n", true},
		{"empty", "", 1, 10, "", true},
		{"beyond", "one\ntwo\n", 5, 1, "... [start_line 5 is beyond end of file; total lines 2]\n", false},
		{"blank lines", "one\r\n\nthree", 1, 3, "1\tone\r\n2\t\n3\tthree\n", true},
		{"padding", strings.Repeat("x\n", 11), 9, 2, "9 \tx\n10\tx\n... [showing 2 of 11 lines; use start_line/line_count to read more.]\n", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			put(t, w, "note", tc.text)
			b, _ := json.Marshal(map[string]any{"path": " note ", "start_line": tc.start, "line_count": tc.count})
			a, err := w.Prepare(context.Background(), model.Call{Name: "read_file", Arguments: string(b)})
			if err != nil {
				t.Fatal(err)
			}
			got, err := a.Execute(context.Background())
			if err != nil || got != "<path>note</path>\n<content>\n"+tc.body+"</content>" || a.FullFileView != tc.full {
				t.Fatalf("%q full=%t err=%v", got, a.FullFileView, err)
			}
		})
	}
	for _, arg := range []string{`{"path":"note","line_count":-1}`, `{"path":"note","start_line":null}`, `{"path":"note","start_line":1.5}`} {
		if _, err := w.Prepare(context.Background(), model.Call{Name: "read_file", Arguments: arg}); err == nil {
			t.Fatal(arg)
		}
	}
}

func TestReadFileLimits(t *testing.T) {
	w := testWorkspace(t)
	read := func(input string, want string) {
		t.Helper()
		put(t, w, "note", input)
		a := prep(t, w, "read_file", map[string]string{"path": "note"})
		out, err := a.Execute(context.Background())
		if err != nil || a.FullFileView || !strings.Contains(out, want) || !utf8.ValidString(out) {
			t.Fatalf("len=%d full=%t err=%v missing %q", len(out), a.FullFileView, err, want)
		}
	}
	read(strings.Repeat("x", 1999)+"é", "... (line truncated)\n... [showing 1 of 1 lines;")
	read(strings.Repeat("x\n", 401), "400\tx\n... [showing 400 of 401 lines;")
	read(strings.Repeat(strings.Repeat("x", 2000)+"\n", 400), "... [showing 130 of 400 lines;")
	read("x\x00", "<content>binary or non-utf8 file omitted (2 bytes)</content>")
	read(strings.Repeat("a", 10<<20)+"\nend", "file snapshot was capped before EOF.")
}
