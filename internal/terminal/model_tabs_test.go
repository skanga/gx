package terminal

import (
	"slices"
	"testing"

	"gx/internal/profile"
	"gx/internal/provider"
)

func TestModelProviderTabs(t *testing.T) {
	var models []provider.CatalogModel
	for _, id := range []string{"local", "xai/grok", "OpenAI/gpt", "anthropic/claude", "google/gemini", "zai/glm"} {
		models = append(models, provider.CatalogModel{ID: id})
	}
	p := modelChoices(models, "xai/grok")
	if !slices.Equal(p.modelTabs, []string{"All", "Anthropic", "OpenAI", "xAI", "Z.AI", "Others"}) {
		t.Fatal(p.modelTabs)
	}
	p.filter("gpt")
	for _, tc := range []struct {
		k     key
		tab   string
		count int
	}{
		{'\t', "Anthropic", 0}, {'\t', "OpenAI", 1}, {backTab, "Anthropic", 0}, {backTab, "All", 1}, {backTab, "Others", 0},
	} {
		p.input(inputEvent{key: tc.k})
		if p.modelTabs[p.modelTab] != tc.tab || len(p.items) != tc.count || p.query != "gpt" {
			t.Fatal(p)
		}
	}
	p.filter("")
	p.input(inputEvent{key: up})
	if p.selected != 1 {
		t.Fatal("Up from first should select last within the tab", p.selected)
	}
	p.input(inputEvent{key: down})
	if p.selected != 0 {
		t.Fatal("Down from last should select first within the tab", p.selected)
	}
	if len(p.items) != 2 || p.items[0].id != "local" || p.items[1].id != "google/gemini" {
		t.Fatal(p.items)
	}
	p = modelChoices([]provider.CatalogModel{{ID: "gpt-1"}, {ID: "gpt-2"}}, "gpt-2")
	p.input(inputEvent{key: '\t'})
	if len(p.modelTabs) != 1 || p.selected != 1 {
		t.Fatal(p)
	}
}

func TestModelPickerDisplayNameKeepsRequestID(t *testing.T) {
	p := modelChoices([]provider.CatalogModel{{ID: "gemini-preview", DisplayName: "Night Sky"}}, "")
	for _, query := range []string{"Night Sky", "gemini-preview"} {
		p.filter(query)
		if len(p.items) != 1 || p.items[0].text != "Night Sky" || p.items[0].id != "gemini-preview" {
			t.Fatalf("query %q: %#v", query, p.items)
		}
	}
}

func TestModelSearchKeepsSelectionAcrossCatalogRefresh(t *testing.T) {
	models := []provider.CatalogModel{{ID: "night-sky"}, {ID: "daylight"}}
	p := modelChoices(models, "daylight")
	p.input(inputEvent{pasted: true, line: "nXght-sky"})
	for _, k := range []key{home, right, selectRight} {
		if done, err := p.input(inputEvent{key: k}); done || err != nil {
			t.Fatalf("moving within search submitted the picker: done=%v err=%v", done, err)
		}
	}
	p = p.refreshedModels(models)
	p.input(inputEvent{key: 'i'})
	done, err := p.input(inputEvent{key: '\r'})
	if err != nil || !done || p.query != "night-sky" || p.items[p.selected].id != "night-sky" {
		t.Fatalf("after correction: query=%q done=%v err=%v", p.query, done, err)
	}
}

func TestConfiguredPickerKeepsRowsAcrossEmptyRefresh(t *testing.T) {
	client := &provider.Client{Protocol: "local", Connection: &profile.ModProvider{}}
	p := liveModelChoices([]provider.CatalogModel{{ID: "alpha"}, {ID: "beta"}}, "alpha", client)
	p.filter("bet")
	p = p.refreshedModels(nil)
	if len(p.items) != 1 || p.items[0].id != "beta" || len(p.modelEntries) != 2 {
		t.Fatalf("selection after empty catalog: %v", p.items)
	}
	p = p.refreshedModels([]provider.CatalogModel{{ID: "beta-new"}})
	if len(p.items) != 1 || p.items[0].id != "beta-new" || p.query != "bet" || len(p.modelEntries) != 1 {
		t.Fatalf("selection after recovery: %v", p.items)
	}
}
