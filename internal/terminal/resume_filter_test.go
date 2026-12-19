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
	if _, err := p.input(inputEvent{key: backTab}); err != nil {
		t.Fatal(err)
	}
	if p.allWorkspaces || p.query != "omega" || len(p.items) != 0 {
		t.Fatalf("reverse tab lost the query or scope: %q", p.query)
	}
	if choose, err := p.input(inputEvent{key: '\r'}); err != nil || choose {
		t.Fatalf("empty picker chose %v, %v", choose, err)
	}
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
		{session.ErrSessionUpdating, "being updated. Wait a moment, then press enter to retry."},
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
	if rows := p.resumeRows(20, 1, syntax.Palette{}, now); len(rows) != 1 || rows[0] != "  Next session" {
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

func TestResumeMenuKeepsColumnsAcrossWindows(t *testing.T) {
	now := time.Unix(120, 0)
	p := sessionPicker{label: "Resume"}
	for i, title := range []string{"A", "Longest title", "  multi\nword  ", "wide界\x1b"} {
		s := &session.Summary{ID: strconv.Itoa(i), Workspace: "/tmp/" + []string{"alpha-worktree", "long-worktree", "x", "y"}[i], Updated: 60000}
		s.Title, s.Turns = title, []int{1, 100, 0, 2}[i]
		p.all = append(p.all, pickerItem{savedSession: s})
	}
	p.filter("")
	for i, want := range []string{"  A                alpha-worktree · 1m · 1 turn", "  Longest title    long-worktree  · 1m · 100 turns", "  multi word       x              · 1m · 0 turns", "  wide界\\x1b       y              · 1m · 2 turns"} {
		p.selected = i
		rows := p.resumeMenuRows(100, 3, syntax.Palette{}, now)
		if len(rows) != 3 || rows[0] != "Sessions 4  [Current workspace]  All workspaces" || rows[2] != want {
			t.Errorf("row %d: %q, want %q", i, rows, want)
		}
	}
	p.allWorkspaces = true
	rows := p.resumeMenuRows(26, 2, syntax.Palette{}, now)
	if rows[0] != "Sessions 4  [All workspace" || strings.Contains(rows[1], "turns") {
		t.Fatal(rows)
	}
}

func TestResumeSearchEditsAndRowNavigation(t *testing.T) {
	p := sessionPicker{label: "Resume"}
	for _, name := range []string{"Title43", "Title42"} {
		s := &session.Summary{ID: name}
		s.Title = name
		p.all = append(p.all, pickerItem{id: name, savedSession: s})
	}
	press := func(keys ...key) {
		t.Helper()
		for _, k := range keys {
			if choose, err := p.input(inputEvent{key: k}); choose || err != nil {
				t.Fatalf("key %v: choose=%v err=%v", k, choose, err)
			}
		}
	}
	p.filter("Ttle43")
	press(home, right, 'i')
	if p.query != "Title43" || len(p.items) != 1 || p.items[0].id != "Title43" {
		t.Fatal(p.query, p.items)
	}
	press(end, selectLeft)
	p.input(inputEvent{pasted: true, line: "2"})
	if p.query != "Title42" || len(p.items) != 1 || p.items[0].id != "Title42" {
		t.Fatal(p.query, p.items)
	}
	press(31, end, 'X', left, del)
	if p.query != "Title43" {
		t.Fatal(p.query)
	}
	p.filter("")
	press(down, home, end)
	if p.selected != 1 {
		t.Fatalf("horizontal cursor motion changed selected session to %d", p.selected)
	}
}

func TestResumeSearchLimitsMatchBytesButKeepsDraft(t *testing.T) {
	p := sessionPicker{label: "Resume"}
	s := session.Summary{ID: "one"}
	s.Title = "界"
	p.replaceResumeRows([]session.Summary{s})
	query := s.Title + strings.Repeat(" ", 256-len(s.Title)) + "missing"
	p.input(inputEvent{pasted: true, line: query})
	check := func() {
		t.Helper()
		if len(p.items) != 1 || p.items[0].id != s.ID || string(p.searchEditor().text) != query || p.searchEditor().cursor != len([]rune(query)) {
			t.Fatalf("matches %d, draft %q, cursor %d", len(p.items), string(p.searchEditor().text), p.searchEditor().cursor)
		}
	}
	check()
	p.replaceResumeRows([]session.Summary{s})
	check()
	p.input(inputEvent{key: '\t'})
	check()
	p.input(inputEvent{key: home})
	p.input(inputEvent{key: 'x'})
	if len(p.items) != 0 {
		t.Fatal("edit within search prefix did not filter results")
	}
}

func BenchmarkResumeCatalog50K(b *testing.B) {
	now := time.Now()
	p := sessionPicker{label: "Resume", all: make([]pickerItem, 50000)}
	for i := range p.all {
		id := strconv.Itoa(i)
		s := &session.Summary{ID: id, Workspace: "/worktrees/alpha", Updated: now.Add(-time.Duration(i) * time.Minute).UnixMilli()}
		s.Title = "Review changes to the application " + id
		s.Turns = i % 100
		p.all[i] = pickerItem{id: id, savedSession: s}
	}
	b.Run("Search", func(b *testing.B) {
		for i := 0; i < b.N; i++ {
			p.filter("49999")
		}
	})
	b.Run("Scroll", func(b *testing.B) {
		p.filter("")
		p.items = p.resumeMatches
		p.resumeRows(112, 25, syntax.Palette{}, now)
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			p.selected = (25000 + i) % len(p.items)
			p.resumeRows(112, 25, syntax.Palette{}, now)
		}
	})
}

func TestResumeColumnRefresh(t *testing.T) {
	now := time.Unix(1710000000, 0)
	p := sessionPicker{label: "Resume", resumeSource: resumeSource{repo: "/work"}}
	rows := make([]session.Summary, 11)
	for i := range rows {
		rows[i].ID = strconv.Itoa(i)
		rows[i].Workspace = "/work"
		rows[i].Title = "short"
		rows[i].Updated = now.Add(-9 * time.Minute).UnixMilli()
	}
	rows[10].Title = "longer title"
	p.replaceResumeRows(rows)
	check := func(at time.Time, title, age int) {
		t.Helper()
		got := p.measureResumeColumns(at)
		if got.title != title || got.age != age {
			t.Fatalf("columns %+v, want title %d age %d", got, title, age)
		}
	}
	check(now, 5, 2)
	p.loadResumePage()
	check(now, 12, 2)
	check(now.Add(time.Minute), 12, 3)
	check(now.Add(51*time.Minute), 12, 2)
	check(now, 12, 2)
	p.filter("short")
	check(now, 5, 2)
	p.filter("")
	rows[0].Title = "new"
	rows[10].Title = "new"
	p.replaceResumeRows(rows)
	check(now, 5, 2)
}

func TestResumeAgeColumn(t *testing.T) {
	for _, limit := range []time.Duration{0, time.Minute, 10 * time.Minute, time.Hour, 10 * time.Hour, 24 * time.Hour, 240 * time.Hour, 2400 * time.Hour, 24000 * time.Hour, 240000 * time.Hour, 2400000 * time.Hour} {
		for _, d := range []time.Duration{limit - time.Millisecond, limit, limit + time.Millisecond} {
			width, until := resumeAgeColumn(d)
			if until <= 0 || width != len(resumeAge(d)) || width != len(resumeAge(d+until-time.Nanosecond)) {
				t.Fatalf("age %v width %d until %v", d, width, until)
			}
		}
	}
}
