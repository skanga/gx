package terminal

import (
	"strings"
	"testing"

	"gx/internal/provider"
	"gx/internal/syntax"
)

func TestModelColumnsKeepFilteredRowsAlignedAndDropWholeFacts(t *testing.T) {
	p := modelChoices([]provider.CatalogModel{
		{ID: "a-short-model", Capabilities: &provider.Capabilities{ContextWindow: 1000000, MaxOutputTokens: 131072, Fast: true}},
		{ID: "provider/much-longer-model-name", Capabilities: &provider.Capabilities{ContextWindow: 256000, MaxOutputTokens: 8192}},
	}, "")
	rows := p.modelRows(90, 5, syntax.Palette{})
	contextColumn := func(row string) int {
		prefix, _, _ := strings.Cut(row, " context")
		return blockWidth(prefix)
	}
	context := contextColumn(rows[2])
	if !strings.Contains(rows[2], " context") || contextColumn(rows[3]) != context || !strings.Contains(rows[2], "Fast mode") {
		t.Fatal(rows)
	}
	p.filter("much-longer")
	if got := p.modelRows(90, 5, syntax.Palette{}); contextColumn(got[2]) != context || !strings.Contains(got[2], "256K context") || !strings.Contains(got[2], "8K output") {
		t.Fatal(got)
	}
	for _, tc := range []struct {
		width                  int
		context, output, speed bool
	}{{90, true, true, true}, {53, true, true, false}, {40, true, false, false}, {25, false, false, false}} {
		p.filter("a-short")
		row := p.modelRows(tc.width, 5, syntax.Palette{})[2]
		if blockWidth(row) > tc.width || strings.Contains(row, " context") != tc.context || strings.Contains(row, " output") != tc.output || strings.Contains(row, "Fast mode") != tc.speed {
			t.Errorf("width %d: %q", tc.width, row)
		}
	}
}

func TestModelRowsScrollAndKeepBothEndsOfWideNames(t *testing.T) {
	p := modelChoices([]provider.CatalogModel{{ID: "first"}, {ID: "second"}, {ID: "長いモデル名-beta"}}, "")
	p.selected = 2
	rows := p.modelRows(12, 4, syntax.Palette{})
	if len(rows) != 4 || !strings.Contains(rows[2], "second") || !strings.Contains(rows[3], "…") || !strings.HasSuffix(rows[3], "beta") || blockWidth(rows[3]) > 12 {
		t.Fatal(rows)
	}
	if rows := p.modelRows(40, 1, syntax.Palette{}); len(rows) != 1 || !strings.Contains(rows[0], "長いモデル名-beta") {
		t.Fatal(rows)
	}
}
