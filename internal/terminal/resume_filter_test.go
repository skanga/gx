package terminal

import (
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"gx/internal/filelock"
	"gx/internal/provider"
	"gx/internal/session"
	"gx/internal/syntax"
)

func TestResumePickerSearch(t *testing.T) {
	build := func(id, title, path, preview string) pickerItem {
		s := &session.Summary{ID: id, Workspace: path}
		s.Title, s.Preview = title, &preview
		return pickerItem{id: id, text: title, savedSession: s}
	}
	fix := build("one", "Fix renderer", "/worktrees/alpha", "inspect footer state")
	review := build("two", "Review sessions", "/worktrees/beta", "")
	literal := build("three", "rvw report", "", "")
	literal.savedSession.Origin = "/archive/omega"
	p := sessionPicker{label: "Resume", localRows: []pickerItem{fix, review}, globalRows: []pickerItem{fix, review, literal}}
	p.all = p.localRows
	check := func(q string, ids ...string) {
		t.Helper()
		p.filter(q)
		var got []string
		for _, item := range p.items {
			got = append(got, item.id)
		}
		if !slices.Equal(got, ids) {
			t.Fatalf("query %q: %v, want %v", q, got, ids)
		}
	}
	check("", "one", "two")
	check("renderer fix", "one")
	check("fxrndr", "one")
	check("rvw", "two")
	check("footer alpha", "one")
	check("wrktrs")
	check("s", "one", "two")
	if _, err := p.input(inputEvent{key: '\t'}); err != nil {
		t.Fatal(err)
	}
	check("rvw", "three")
	check("omega", "three")
}

func TestResumeRowsAfterOpenFailure(t *testing.T) {
	now := time.Unix(1000, 0)
	s := &session.Summary{ID: "first", Workspace: "/tmp/work", Updated: now.Add(-8 * time.Minute).UnixMilli()}
	s.Title, s.Turns = "Review changes", 24
	second := *s
	second.ID, second.Title = "second", "Next session"
	p := sessionPicker{label: "Resume", all: []pickerItem{{savedSession: s}, {savedSession: &second}}}
	p.filter("")
	for _, tc := range []struct {
		err  error
		text string
	}{
		{filelock.ErrBusy, "open in another gx"}, {provider.ErrConnectionChanged, "changed in settings"},
		{provider.ErrConnectionRemoved, "no longer in settings"}, {os.ErrNotExist, "Unable to resume"},
	} {
		p.resumeFailure = resumeFailureText(tc.err)
		rows := p.resumeRows(100, 4, syntax.Palette{}, now)
		if !strings.Contains(rows[0], tc.text) || !strings.Contains(rows[1], s.Title) || !strings.Contains(rows[1], "work · 8m · 24 turns") {
			t.Fatal(rows)
		}
		rows = p.resumeRows(30, 1, syntax.Palette{}, now)
		if len(rows) != 1 || !strings.Contains(rows[0], "Review changes · retry") {
			t.Fatal(rows)
		}
	}
	p.input(inputEvent{key: down})
	if p.resumeFailure != "" || p.selected != 1 {
		t.Fatal(p.resumeFailure, p.selected)
	}
	if rows := p.resumeRows(20, 1, syntax.Palette{}, now); len(rows) != 1 || rows[0] != "Next session" {
		t.Fatal(rows)
	}
	p.resumeFailure = resumeFailureText(filelock.ErrBusy)
	p.filter("review")
	if p.resumeFailure != "" || len(p.items) != 1 {
		t.Fatal(p.resumeFailure, p.items)
	}
}

func TestResumePagesSearchEntireCatalog(t *testing.T) {
	p := sessionPicker{label: "Resume", resumePageSize: resumePageLimit(17)}
	for i := 0; i < 23; i++ {
		s := &session.Summary{ID: strconv.Itoa(i)}
		s.Title = "Review " + s.ID
		p.all = append(p.all, pickerItem{id: s.ID, text: s.Title, savedSession: s})
	}
	p.filter("")
	check := func(count, selected int, more bool) {
		t.Helper()
		if len(p.items) != count || p.selected != selected || p.hasMoreSessions() != more {
			t.Fatalf("page count %d, selection %d, more %v", len(p.items), p.selected, p.hasMoreSessions())
		}
		rows := p.resumeRows(60, 4, syntax.Palette{}, time.Now())
		if strings.Contains(strings.Join(rows, "\n"), "Load more") != more {
			t.Fatal(rows)
		}
	}
	check(10, 0, true)
	p.selected = 8
	p.input(inputEvent{key: down})
	check(20, 9, true)
	chosen, err := p.input(inputEvent{submit: true, line: "21"})
	if chosen || err != nil {
		t.Fatal(chosen, err)
	}
	check(23, 20, false)
	p.filter("Review 22")
	check(1, 0, false)
	if p.items[0].id != "22" {
		t.Fatal(p.items[0].id)
	}
	p.resumePageSize = resumePageLimit(28)
	p.filter("")
	check(21, 0, true)
}
