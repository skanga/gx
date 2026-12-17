package terminal

import (
	"strings"
	"testing"

	"github.com/rivo/uniseg"
)

func TestHelpCategoryNavigation(t *testing.T) {
	p := openCommandHelp(false, false)
	for _, tc := range []struct {
		key             key
		label, commands string
	}{
		{backTab, "Product", "/feedback /trace"},
		{backTab, "Extensions", "/mcp /hook /skills /trust"},
		{backTab, "Agents", ""},
		{'\t', "Extensions", "/mcp /hook /skills /trust"},
		{'\t', "Product", "/feedback /trace"},
	} {
		p.edit(inputEvent{key: tc.key})
		var names []string
		for _, m := range p.matches {
			names = append(names, m.name)
		}
		if helpGroups[p.category-1].label != tc.label || strings.Join(names, " ") != tc.commands {
			t.Fatalf("category %d: %v", p.category, names)
		}
	}
	p.edit(inputEvent{key: '\t'})
	if p.category != 0 {
		t.Fatal("expected All")
	}
	p.edit(inputEvent{key: '\t'})
	p.edit(inputEvent{key: '\t'})
	if p.matches[2].name != "/resume" || p.matches[3].name != "/launch" {
		t.Fatal(p.matches)
	}
}

func TestHelpHeaderKeepsSelectedCategory(t *testing.T) {
	p := openCommandHelp(false, false)
	p.edit(inputEvent{key: backTab})
	for width := 1; width <= 160; width++ {
		row := p.header(width)
		if uniseg.StringWidth(row) > width || width >= 9 && !strings.Contains(row, "[Product]") {
			t.Fatalf("width %d: %q", width, row)
		}
	}
	for width, want := range map[int]string{9: "[Product]", 21: "Commands 2  [Product]", 30: "Commands 2  All  …  [Product]"} {
		if got := p.header(width); got != want {
			t.Errorf("width %d: got %q want %q", width, got, want)
		}
	}
}
