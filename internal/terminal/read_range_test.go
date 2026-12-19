package terminal

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gx/internal/model"
)

func TestReadRangeRows(t *testing.T) {
	for _, tc := range []struct{ fields, suffix string }{
		{`"start_line":15,"line_count":186`, " L15-200"},
		{`"start_line":15`, " L15+"},
		{`"line_count":200`, " L1-200"},
		{`"line_count":1,"start_line":2`, " L2-2"},
		{`"start_line":1,"line_count":0`, ""},
		{`"start_line":4611686018427387904,"line_count":6917529027641081856`, " L4611686018427387904-9223372036854775807"},
		{`"line_count":1.5,"nested":{"start_line":2}`, ""},
	} {
		var g toolGroup
		args := `{"path":"src/odd\tname.zig",` + tc.fields + `}`
		g.add(model.Call{Name: "read_file", Arguments: args}, "", "completed", "", nil)
		label := `odd\x09name.zig` + tc.suffix
		if got := g.text(false); got != "● Read "+label+"\n" {
			t.Errorf("%s: %q", args, got)
		}
		if got := streamingToolLabel("read_file", args); got != "Reading "+label {
			t.Errorf("preview %s: %q", args, got)
		}
	}
}

func TestMergedReadRanges(t *testing.T) {
	var g toolGroup
	g.linkFiles = true
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(dir, "main.zig")
	if err := os.WriteFile(target, nil, 0600); err != nil {
		t.Fatal(err)
	}
	name := storyFileLink("main.zig", target)
	for i, start := range []string{"1", "41", "81"} {
		g.add(model.Call{Name: "read_file", Arguments: `{"path":"src/main.zig","line_count":40,"start_line":` + start + `}`}, target, "completed", "", nil)
		if i == 0 && g.text(false) != "● Read "+name+" L1-40\n" {
			t.Fatal(g.text(false))
		}
	}
	if got := g.text(false); got != "● Read "+name+" · 3 parts\n" {
		t.Fatal(got)
	}
	g.add(model.Call{Name: "read_file", Arguments: `{"path":"other.go","line_count":2}`}, "", "completed", "", nil)
	if got := g.text(false); strings.Contains(got, " L") || !strings.Contains(got, "other.go") {
		t.Fatal(got)
	}
}
