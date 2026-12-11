package terminal

import (
	"testing"
	"time"

	"gx/internal/model"
	"gx/internal/session"
	"gx/internal/testutil"
)

func TestResumeCatalogRefreshWhileSearching(t *testing.T) {
	storage, repo := t.TempDir(), testutil.Workspace(t)
	save := func(title string) string {
		t.Helper()
		s, err := session.Open(storage, repo, false)
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		if err := s.Append(model.Message{Role: "user", Content: title}); err != nil {
			t.Fatal(err)
		}
		return s.ID()
	}
	first := save("First conversation")
	l := resumeCatalogLoader{async: true}
	p := sessionPicker{label: "Resume", resumeSource: resumeSource{storage: storage, repo: repo}, resumeLoader: &l}
	collect := func() {
		t.Helper()
		for l.result != nil {
			select {
			case page := <-l.result:
				l.receive(&p, page)
			case <-time.After(5 * time.Second):
				t.Fatal("catalog did not finish")
			}
		}
	}
	p.filter("")
	if p.prefix() != "Resume> " || p.resumeStateText() != "Loading sessions…" {
		t.Fatalf("initial picker: %q %q", p.prefix(), p.resumeStateText())
	}
	collect()
	if p.prefix() != "Resume [1/1]> " {
		t.Fatal(p.prefix())
	}
	if len(p.items) != 1 || p.items[0].id != first {
		t.Fatal(p.items)
	}
	reopened := sessionPicker{label: "Resume", resumeSource: p.resumeSource, resumeLoader: &l}
	reopened.filter("First")
	if l.result != nil || len(reopened.items) != 1 || reopened.items[0].id != first {
		t.Fatal("reopening the picker should immediately show the held catalog")
	}
	added := save("Second conversation")
	p.filter("Second")
	if l.result != nil || len(p.items) != 0 {
		t.Fatal("fresh catalog should be reused")
	}
	p.resumeLoaded = time.Now().Add(-6 * time.Second)
	p.filter("First")
	pending := l.result
	if pending == nil || len(p.items) != 1 || p.items[0].id != first {
		t.Fatal("stale rows should remain selectable during refresh")
	}
	p.filter("Second")
	if l.result != pending {
		t.Fatal("editing a query started another catalog scan")
	}
	collect()
	if len(p.items) != 1 || p.items[0].id != added {
		t.Fatal(p.items)
	}
}

func TestResumeCatalogKeepsSelectionWhenLegacyRowsArrive(t *testing.T) {
	l := resumeCatalogLoader{async: true}
	p := sessionPicker{label: "Resume", resumeSource: resumeSource{repo: "/repo", active: "current"}, resumeLoader: &l}
	row := func(id string) session.Summary {
		s := session.Summary{ID: id, Workspace: "/repo"}
		s.Title = id
		return s
	}
	initial := []session.Summary{row("current"), row("first"), row("selected")}
	l.receive(&p, resumeCatalogPage{source: p.resumeSource, rows: initial, partial: true})
	p.selected = 1
	l.receive(&p, resumeCatalogPage{source: p.resumeSource, rows: append([]session.Summary{row("legacy")}, initial...)})
	if len(p.items) != 3 || p.selected != 2 || p.items[p.selected].id != "selected" {
		t.Fatal(p.items, p.selected)
	}
}
