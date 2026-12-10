package terminal

import (
	"slices"
	"testing"

	"gx/internal/session"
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
