package terminal

import (
	"strings"
	"testing"

	"gx/internal/mcp"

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

func TestHelpSearchAcrossFields(t *testing.T) {
	p := openCommandHelp(false, false)
	for query, want := range map[string]string{
		"session rsm":  "/resume",
		"account blnc": "/credits",
		"PRDCT":        "",
		"product":      "/feedback /trace",
		"/img":         "/image",
	} {
		p.query.set(query)
		p.filter()
		var got []string
		for _, entry := range p.matches {
			got = append(got, entry.name)
		}
		if strings.Join(got, " ") != want {
			t.Errorf("%q got %v want %q", query, got, want)
		}
	}
}

func TestHelpPrefersLiteralMatchesInCatalogOrder(t *testing.T) {
	p := commandHelp{all: []helpEntry{
		{slashCommand: slashCommand{name: "/first", description: "manage abc"}, group: 1},
		{slashCommand: slashCommand{name: "/alphabetic"}, group: 2},
		{slashCommand: slashCommand{name: "/abc"}, group: 1},
	}}
	p.query.set("abc")
	p.filter()
	if len(p.matches) != 2 || p.matches[0].name != "/first" || p.matches[1].name != "/abc" {
		t.Fatal(p.matches)
	}
	p.category = 2
	p.filter()
	if len(p.matches) != 1 || p.matches[0].name != "/alphabetic" {
		t.Fatal(p.matches)
	}
}

func TestHelpSelectExactWithTrailingWhitespace(t *testing.T) {
	p := openCommandHelp(false, false)
	for _, query := range []string{"/image ", "/img\t "} {
		p.query.set(query)
		p.filter()
		if name, stage := p.selection(); name != strings.TrimSpace(query) || stage {
			t.Errorf("%q selected %q stage=%v", query, name, stage)
		}
	}
	p.query.set("session rsm")
	p.filter()
	if name, stage := p.selection(); name != "/resume" || stage {
		t.Errorf("selected %q stage=%v", name, stage)
	}
}

func TestHelpFindsCommandArguments(t *testing.T) {
	for _, tc := range []struct{ query, want string }{
		{"mcp reject", "/mcp"},
		{"hooks untrust", "/hook"},
		{"skills create", "/skills"},
		{"mods disable", "/mods"},
		{"permissions revoke", "/permissions"},
		{"permissions reset", "/permissions"},
		{"allowlist effective", "/allowlist"},
		{"logout disconnect", "/logout"},
	} {
		p := openCommandHelp(true, false)
		p.query.set(tc.query)
		p.filter()
		if name, stage := p.selection(); name != tc.want || !stage {
			t.Errorf("%q selected %q stage=%v", tc.query, name, stage)
		}
	}
}

func TestPanelCursorKeepsSelection(t *testing.T) {
	p := openCommandHelp(false, false)
	s := &settingsPanel{}
	for _, ev := range []inputEvent{{key: down}, {key: home}, {key: insertNewline}, {pasted: true, line: "  "}} {
		p.edit(ev)
		s.input(ev)
		if p.selected != 1 || s.selected != 1 {
			t.Fatalf("%+v reset selection: help %d settings %d", ev, p.selected, s.selected)
		}
	}
	p.edit(inputEvent{key: 'a'})
	s.input(inputEvent{key: 'a'})
	if p.selected != 0 || s.selected != 0 {
		t.Fatal("changed filter should select the first match")
	}
}

func TestHelpSearchByTask(t *testing.T) {
	for query, want := range map[string]string{
		"runtime configuration":            "/status",
		"session ID":                       "/status",
		"managed processes":                "/clear",
		"saved session":                    "/resume",
		"reasoning effort model":           "/model",
		"usage and spend":                  "/usage",
		"summarize context":                "/compact",
		"color theme":                      "/theme",
		"additional workspace directories": "/workspace",
		"status line segments":             "/statusline",
		"open agents":                      "/agents",
		"diagnostic trace":                 "/trace",
	} {
		p := openCommandHelp(false, false)
		p.edit(inputEvent{pasted: true, line: query})
		if got, _ := p.selection(); got != want {
			t.Errorf("%q got %q want %q", query, got, want)
		}
	}
}

func TestMCPFilterCursorPreservesServer(t *testing.T) {
	rows := []mcp.ServerCompletion{{Name: "alpha"}, {Name: "basil"}}
	panel := mcpMenu{servers: rows, listIndex: 1}
	panel.listFilter.set("a")
	panel.edit(inputEvent{key: home}, nil)
	if panel.listIndex != 1 || panel.listFilter.cursor != 0 {
		t.Fatal("moving cursor changed server selection")
	}
	panel.edit(inputEvent{key: 'b'}, func() []mcp.ServerCompletion { return rows })
	if panel.listIndex != 0 || len(panel.servers) != 1 || panel.servers[0].Name != "basil" {
		t.Fatal("editing filter should reset selection")
	}
}
