package terminal

import (
	"fmt"
	"io"
	"slices"
	"testing"

	"gx/internal/model"
	"gx/internal/provider"
)

func TestInlineModelCompletionRanking(t *testing.T) {
	catalog := []provider.CatalogModel{{ID: "openai/gpt-4.5-preview"}, {ID: "openai/gpt-5"}, {ID: "anthropic/claude-opus-4.8"}, {ID: "acme/gpt5-lite"}}
	for _, tc := range []struct {
		query string
		want  []string
	}{
		{"gpt5", []string{"acme/gpt5-lite", "openai/gpt-5", "openai/gpt-4.5-preview"}},
		{"anthropic opus", []string{"anthropic/claude-opus-4.8"}},
	} {
		rows, _ := modelCompletions(catalog, "", tc.query, false)
		var ids []string
		for _, row := range rows {
			ids = append(ids, row.name)
		}
		if !slices.Equal(ids, tc.want) {
			t.Fatal(tc.query, ids)
		}
	}
	for i := 0; i < 40; i++ {
		catalog = append(catalog, provider.CatalogModel{ID: fmt.Sprintf("extra/%d", i)})
	}
	rows, selected := modelCompletions(catalog, "extra/39", "", true)
	if len(rows) != 32 || selected != 31 || rows[selected].name != "extra/39" || rows[0].name != catalog[0].ID {
		t.Fatal(selected, rows)
	}
}

func TestInlineModelColumns(t *testing.T) {
	rows := []provider.CatalogModel{{ID: "acme/think", Capabilities: &provider.Capabilities{Efforts: []string{"low", "high"}, Fast: true}}, {ID: "acme/plain"}}
	c := composer{modelOptions: func() ([]provider.CatalogModel, string, string) { return rows, "acme/plain", "low" }}
	c.set("/model")
	c.slash.update(&c)
	c.slashKey('\t')
	if c.slash.items[c.slash.selected].name != "acme/plain" {
		t.Fatal(c.slash.items)
	}
	c.set("/model th")
	c.slash.update(&c)
	if !c.slashKey('\t') || string(c.text) != "/model acme/think" {
		t.Fatal(string(c.text))
	}
	if !c.slashKey('\r') || c.slash.items[c.slash.selected].name != "low" {
		t.Fatal(c.slash)
	}
	c.slashKey(down)
	if !c.slashKey('\r') || string(c.text) != "/model acme/think high " || c.slash.items[c.slash.selected].name != "fast" {
		t.Fatal(string(c.text), c.slash)
	}
	c.slashKey(up)
	if c.slashKey('\r') || string(c.text) != "/model acme/think high normal" {
		t.Fatal(string(c.text))
	}
	for _, tc := range []struct{ line, stage string }{
		{"/model acme/think", "effort"},
		{"/model acme/think high", "speed"},
	} {
		c.set(tc.line)
		c.slash.update(&c)
		if !c.slashKey('\r') || c.slash.modelStage != tc.stage {
			t.Fatalf("Enter on %q should open %s", tc.line, tc.stage)
		}
	}
	for _, line := range []string{"/model missing-id", "/model acme/think high fast"} {
		c.set(line)
		c.slash.update(&c)
		if c.slashKey('\r') || string(c.text) != line {
			t.Fatal(line, string(c.text))
		}
	}
}

func TestInlineModelWithSpaces(t *testing.T) {
	catalog := []provider.CatalogModel{{ID: "local"}, {ID: "local  thinker", Capabilities: &provider.Capabilities{Efforts: []string{"high"}}}}
	c := composer{modelOptions: func() ([]provider.CatalogModel, string, string) { return catalog, "local", "auto" }}
	c.set("/model local  th")
	c.slash.update(&c)
	if len(c.slash.items) != 1 || c.slash.items[0].name != "local  thinker" {
		t.Fatalf("partial multi-word ID returned %v", c.slash.items)
	}
	c.set("/model thinker")
	c.slash.update(&c)
	if !c.slashKey('\r') || string(c.text) != "/model local  thinker " {
		t.Fatal(string(c.text))
	}
	c.slashKey(down)
	if c.slashKey('\r') {
		t.Fatal("expected completed command")
	}
	args := modelCommandArgs(catalog, string(c.text[len("/model "):]))
	if !slices.Equal(args, []string{"local  thinker", "high"}) {
		t.Fatal(args)
	}
}

func TestModelPickerKeepsPortableEffort(t *testing.T) {
	rows := []provider.CatalogModel{{ID: "think", Capabilities: &provider.Capabilities{Efforts: []string{"low", "high"}, Fast: true}}}
	for _, explicit := range []bool{false, true} {
		c := composer{modelOptions: func() ([]provider.CatalogModel, string, string) { return rows, "other", "max" }}
		c.set("/model think")
		c.slash.update(&c)
		c.slashKey('\r')
		if explicit {
			c.slashKey('\t') // Tab writes the visible level as an explicit choice.
		}
		c.slashKey('\r')
		c.slashKey(left)
		c.slashKey('\r')
		c.slashKey('\t') // Completing the speed keeps the effort choice.
		if c.slashKey('\r') || string(c.text) != "/model think high fast" || c.slash.keepModelEffort == explicit {
			t.Fatalf("explicit %t: %q, keep effort %t", explicit, string(c.text), c.slash.keepModelEffort)
		}
	}
}

func TestCatalogPickerModelQuery(t *testing.T) {
	catalog := []provider.CatalogModel{{ID: "local"}, {ID: "local  thinker", Capabilities: &provider.Capabilities{Efforts: []string{"high"}}}, {ID: "openai/other"}}
	p := liveModelChoices(catalog, "local", nil)
	for _, q := range []string{"local  thinker high", "/model local  thinker high fast"} {
		p.filter(q)
		entry, query := p.modelQuery()
		if entry == nil || entry.ID != "local  thinker" || len(p.items) != 1 || p.items[0].id != entry.ID || modelCommandArgs(catalog, query)[1] != "high" {
			t.Fatalf("query %q: %v, %v", q, entry, p.items)
		}
	}
	p.filter("local  th")
	if entry, _ := p.modelQuery(); entry != nil || len(p.items) != 1 || p.items[0].id != "local  thinker" {
		t.Fatalf("partial name treated as command: %v, %v", entry, p.items)
	}
}

func TestModelOptionSearchAndWrap(t *testing.T) {
	term := Terminal{Out: io.Discard}
	catalog := []provider.CatalogModel{{ID: "acme/think", Capabilities: &provider.Capabilities{Efforts: []string{"low", "high"}, Fast: true, Ultrafast: true}}}
	current := model.TurnSelection{Effort: "auto"}
	p := liveModelChoices(catalog, "acme/think", nil)
	check := func(label, id string, k key) {
		t.Helper()
		if choose, err := p.input(inputEvent{key: k}); choose || err != nil || p.label != label || len(p.items) == 0 || p.items[p.selected].id != id {
			t.Fatalf("%s key %d: %v at %d err=%v", label, k, p.items, p.selected, err)
		}
	}
	p, _ = term.nextModelStage(p, current)
	check("Reasoning", "high", up)
	check("Reasoning", "auto", down)
	check("Reasoning", "high", 'h')
	check("Reasoning", "high", 'g')
	p, _ = term.nextModelStage(p, current)
	check("Speed", "ultrafast", up)
	check("Speed", "normal", down)
	check("Speed", "ultrafast", 'u')
	check("Speed", "ultrafast", 'f')
	check("Speed", "ultrafast", 's')
	next, choice := term.nextModelStage(p, current)
	if next != nil || choice.Model != "acme/think" || choice.Effort != "high" || !choice.Ultrafast || choice.Fast {
		t.Fatal(choice)
	}
}

func TestModelPickerLimitsSearchWithoutTruncatingDraft(t *testing.T) {
	p := modelChoices([]provider.CatalogModel{{ID: "acme/think"}}, "")
	q := fmt.Sprintf("%-256s", "think") + "unknown"
	p.input(inputEvent{pasted: true, line: q})
	if len(p.items) != 1 || p.query != q || string(p.searchEditor().text) != q {
		t.Fatalf("query %q, matches %v", p.query, p.items)
	}
}
