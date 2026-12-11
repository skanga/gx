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

func TestModelGroupsFollowSearchHeightAndSelection(t *testing.T) {
	pass := &provider.Capabilities{TokenPass: true, Fast: true}
	p := modelChoices([]provider.CatalogModel{
		{ID: "paid"}, {ID: "covered-one", Capabilities: pass}, {ID: "paid-two"},
		{ID: "covered-two", Capabilities: pass}, {ID: "covered-variant", FastVariantOf: "covered-one"},
		{ID: "paid-variant", FastVariantOf: "paid"}, {ID: "orphan", FastVariantOf: "absent"},
	}, "paid")
	if p.selected != 2 || len(p.items) != 6 || p.items[p.selected].id != "paid" {
		t.Fatal(p.items, p.selected)
	}
	rows := p.modelRows(80, 22, syntax.Palette{})
	for i, want := range []string{"Token Pass", "covered-one", "covered-two", "", "All Models", "paid (current)"} {
		if !strings.HasSuffix(rows[i+2], want) || (want == "" && rows[i+2] != "") {
			t.Fatalf("row %d: %q", i+2, rows)
		}
	}
	p.selected = len(p.items) - 1
	if got := p.modelRows(80, 7, syntax.Palette{}); !strings.Contains(got[len(got)-1], "orphan") {
		t.Fatal(got)
	}
	p.filter("covered")
	filtered := p.modelRows(80, 22, syntax.Palette{})
	if len(filtered) != len(rows) || strings.Contains(strings.Join(filtered, " "), "All Models") || !strings.Contains(filtered[2], "Token Pass") || !strings.Contains(filtered[2], "covered-one") {
		t.Fatal(filtered)
	}
	p.filter("")
	short := p.modelRows(80, 6, syntax.Palette{})
	if strings.Contains(strings.Join(short, " "), "All Models") || !strings.Contains(short[2], "Token Pass") || !strings.Contains(short[2], "covered-one") {
		t.Fatal(short)
	}
}
