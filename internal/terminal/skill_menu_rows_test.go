package terminal

import (
	"strings"
	"testing"

	"github.com/rivo/uniseg"

	"gx/internal/syntax"
	"gx/internal/workspace"
)

func TestInlineSkillRows(t *testing.T) {
	p := inlineSkills{}
	for _, name := range []string{"one", "longest-skill-name", "three", "four", "five", "six", "seven"} {
		p.catalog = append(p.catalog, workspace.Skill{Name: name, MenuSource: "global opencode"})
	}
	p.filter("")
	plain := syntax.Palette{}
	rows := p.rows(80, 8, plain)
	if len(rows) != 8 || rows[0] != "skills   < All >" || rows[1] != "" || rows[7] != "  ↓ 2 more" || uniseg.StringWidth(strings.Split(rows[2], "OpenCode")[0]) != 26 {
		t.Fatal(rows)
	}
	p.selected = 6
	rows = p.rows(80, 8, plain)
	if p.layout.first != 2 || !strings.HasPrefix(rows[6], "❯ seven") || rows[7] != "" || strings.Index(rows[2], "OpenCode") != 26 {
		t.Fatal(rows)
	}
	for width := 1; width <= 24; width++ {
		rows = p.rows(width, 1, plain)
		if len(rows) != 1 || uniseg.StringWidth(rows[0]) > width {
			t.Fatalf("%d: %q", width, rows)
		}
	}
	p.selected = 1
	rows = p.rows(10, 1, syntax.Builtin(false))
	if !strings.Contains(rows[0], "…") || !strings.Contains(rows[0], "longest") {
		t.Fatal(rows)
	}
	p.source = 1
	p.filter("three")
	rows = p.rows(40, 4, plain)
	if len(rows) != 4 || rows[0] != "skills   < gx >" || rows[2] != "  no matching skills." {
		t.Fatal(rows)
	}
	p.filter("missing")
	if got := p.rows(40, 4, plain); len(got) != 0 {
		t.Fatal(got)
	}
}

func TestSkillPickerRows(t *testing.T) {
	p := sessionPicker{label: "Skills"}
	plain := syntax.Palette{}
	rows := p.skillRows(60, 4, plain)
	if rows[2] != "  no skills." || rows[3] != "  add one to ~/.gx/skills." {
		t.Fatal(rows)
	}
	for _, s := range []workspace.Skill{
		{Name: "regular", MenuSource: "workspace .gx"},
		{Name: "custom", MenuSource: "mod utilities", ModName: "utilities"},
		{Name: "unsafe\x1b[2J", MenuSource: "workspace .codex"},
	} {
		p.all = append(p.all, pickerItem{skill: &s})
	}
	p.filter("")
	rows = p.skillRows(60, 8, plain)
	if !strings.Contains(rows[2], "gx · Workspace") || !strings.Contains(rows[3], "mod utilities") || !strings.Contains(rows[4], `unsafe\x1b[2J`) {
		t.Fatal(rows)
	}
	p.filter("absent")
	rows = p.skillRows(60, 1, plain)
	if len(rows) != 1 || rows[0] != "  no matching skills." {
		t.Fatal(rows)
	}
}
