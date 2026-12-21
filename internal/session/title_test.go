package session

import (
	"strings"
	"testing"

	"gx/internal/model"
)

func TestRenameValidationAndPersistence(t *testing.T) {
	profile, repo := t.TempDir(), t.TempDir()
	s, err := Open(profile, repo, false)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for _, input := range []string{"  ", "''", "line one\nline two", "bad\ttitle", "bad\x07title", string([]byte{0xff}), strings.Repeat("é", 121)} {
		if _, _, err = s.Rename(input); err == nil {
			t.Fatalf("accepted %q", input)
		}
	}
	for _, tc := range []struct {
		raw, want string
		same      bool
	}{
		{"  ' héllo ✓ ' ", "héllo ✓", false},
		{"héllo ✓", "héllo ✓", true},
		{`"a" and "b"`, `"a" and "b"`, false},
		{`"unbalanced`, `"unbalanced`, false},
		{strings.Repeat("é", 120), strings.Repeat("é", 120), false},
		{"Release checklist", "Release checklist", false},
	} {
		title, same, err := s.Rename(tc.raw)
		if err != nil || title != tc.want || same != tc.same {
			t.Fatal(title, same, err)
		}
	}
	for _, m := range []model.Message{{Role: "user", Content: "Regression check"}, {Role: "assistant", Content: "Passed."}} {
		if err = s.Append(m); err != nil {
			t.Fatal(err)
		}
	}
	check := func(id, want string) {
		t.Helper()
		page, err := SavedPage(profile, repo, false, 100, "")
		if err != nil {
			t.Fatal(err)
		}
		for _, row := range page.Sessions {
			if row.ID == id {
				if row.Title != want || row.Preview != nil || row.Turns != 1 {
					t.Fatal(row)
				}
				return
			}
		}
		t.Fatal("missing session", id)
	}
	check(s.ID(), "Release checklist")
	source := s.ID()
	for i := 0; i < 2; i++ {
		f, err := Fork(profile, repo, source)
		if err != nil {
			t.Fatal(err)
		}
		source = f.ForkID
		check(source, "Release checklist (fork)")
	}
	check(s.ID(), "Release checklist")
}

func TestNativeSummaryUsesOnlyBoundedFirstPromptTitle(t *testing.T) {
	long := strings.Repeat("x", 238)
	for _, tc := range []struct{ prompt, title string }{
		{" \n\t one two three four five six seven eight nine\nextra details", "one two three four five six seven eight"},
		{long + " ✓", long},
		{long + " abc", long + " a"},
		{"one\u00a0two three", "one\u00a0two three"},
	} {
		d := summarize(snapshot{Messages: []model.Message{{Role: "user", Content: tc.prompt}}, Interrupted: true}, 1)
		if d.Preview != nil || d.Title != tc.title || d.Turns != 1 {
			t.Fatalf("summary = %+v, want %q without preview", d, tc.title)
		}
	}
}
