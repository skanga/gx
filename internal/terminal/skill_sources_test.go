package terminal

import (
	"testing"

	"gx/internal/workspace"
)

func TestSkillPickerSourceCycle(t *testing.T) {
	p := sessionPicker{label: "Skills"}
	for _, skill := range []workspace.Skill{
		{Name: "one", MenuSource: "global .gx"}, {Name: "two", MenuSource: "workspace .fx"},
		{Name: "three", MenuSource: "workspace skills/"}, {Name: "four", MenuSource: "global opencode"},
		{Name: "five", MenuSource: "mod tools", ModName: "tools"},
	} {
		p.all = append(p.all, pickerItem{skill: &skill, search: skill.Name})
	}
	p.filter("")
	for _, want := range []struct {
		k      key
		source string
		n      int
	}{
		{'\t', "gx", 2}, {'\t', "Workspace", 1}, {'\t', "OpenCode", 1}, {'\t', "All", 5}, {backTab, "OpenCode", 1},
	} {
		_, err := p.input(inputEvent{key: want.k})
		if err != nil || skillSources[p.skillSource] != want.source || len(p.items) != want.n {
			t.Fatalf("want %s/%d got %s %v", want.source, want.n, p.prefix(), err)
		}
	}
	p.filter("one")
	if len(p.items) != 0 {
		t.Fatal("query escaped selected source")
	}
	p.cycleSkillSource(1)
	if p.query != "one" || len(p.items) != 1 || p.items[0].skill.Name != "one" {
		t.Fatal(p)
	}
}

func TestInlineSkillMentionEnter(t *testing.T) {
	catalog := []workspace.Skill{
		{Name: "review", Description: "review. feedback! feedback/"}, {Name: "my.skill"},
	}
	for _, tc := range []struct{ query, selected string }{
		{"review.", ""}, {"feedback!", ""}, {"feedback/", ""}, {"my.sk", "my.skill"},
		{"REVIEW", "review"}, {"review:", ""}, {"feedba", "review"}, {"review界", ""},
	} {
		var c composer
		c.set("Use $" + tc.query)
		c.inline = &inlineSkills{catalog: catalog, start: 4}
		c.updateInline()
		if accepted := c.inlineKey('\r'); accepted != (tc.selected != "") {
			t.Errorf("Enter after %q accepted a completion: %t", tc.query, accepted)
		} else if accepted && string(c.text) != "Use $"+tc.selected+" " {
			t.Error(tc.query, string(c.text))
		}
	}
}

func TestSkillMatchRanksFieldsAndWords(t *testing.T) {
	p := sessionPicker{label: "Skills"}
	for _, s := range []workspace.Skill{
		{Name: "ax-by-cz"}, {Name: "a-b-c"}, {Name: "path", Path: "/abc"},
		{Name: "source", MenuSource: "workspace abc"}, {Name: "notes", Description: "abc"},
		{Name: "xabc"}, {Name: "abc-more"}, {Name: "ABC"},
	} {
		p.all = append(p.all, pickerItem{skill: &s})
	}
	p.filter("abc")
	want := []string{"ABC", "abc-more", "xabc", "notes", "source", "path", "a-b-c", "ax-by-cz"}
	if len(p.items) != len(want) {
		t.Fatal(p.items)
	}
	for i, name := range want {
		if p.items[i].skill.Name != name {
			t.Errorf("rank %d: got %s, want %s", i, p.items[i].skill.Name, name)
		}
	}
	p.filter("WORK abc")
	if len(p.items) != 1 || p.items[0].skill.Name != "source" {
		t.Fatal(p.items)
	}
}

func TestInlineSkillSourceWithNoMatchingRows(t *testing.T) {
	var c composer
	c.set("$man")
	c.inline = &inlineSkills{catalog: []workspace.Skill{
		{Name: "managed", MenuSource: "global .codex"}, {Name: "zeta", MenuSource: "global .gx"},
	}}
	c.updateInline()
	if !c.inlineKey('\t') || len(c.inline.matches) != 0 || c.inlineKey('\r') || string(c.text) != "$man" {
		t.Fatal(c.inline, string(c.text))
	}
	if !c.inlineKey(backTab) || !c.inlineKey('\r') || string(c.text) != "$managed " {
		t.Fatal(c.inline, string(c.text))
	}
}

func TestPastedSkillsSelectFirstVisibleMention(t *testing.T) {
	catalog := []workspace.Skill{
		{Name: "alpha-tool", Description: "alpha. workflow"},
		{Name: "review", Path: "first"}, {Name: "review", Path: "second"}, {Name: "my.skill"},
	}
	for _, tc := range []struct {
		before, paste, after, name string
		down, owned                bool
	}{
		{"", "λ $alpha. $rev, then $my.sk", "λ $alpha. $review, then $my.sk", "review", true, false},
		{"", "see @\"my $rev\" and $my.sk here", "see @\"my $rev\" and $my.skill here", "my.skill", false, false},
		{"$alpha", ". $rev", "$alpha. $review ", "review", false, true},
		{"$rev", " with $my.sk", "$review with $my.sk", "review", false, false},
		{"", "$rev界", "$review 界", "review", false, true},
	} {
		var c composer
		c.set(tc.before)
		c.loadSkills = func() []workspace.Skill { return catalog }
		c.updateInline()
		start, end := c.selectedRange()
		if !c.insertPaste(tc.paste, true) {
			t.Fatal(tc)
		}
		c.pastedSkills(start, end)
		if tc.down {
			c.inlineKey(down)
		}
		if !c.inlineKey('\r') || string(c.text) != tc.after || len(c.bound) != 1 {
			t.Errorf("%q + %q produced %q", tc.before, tc.paste, string(c.text))
			continue
		}
		b := c.bound[0]
		if b.skill.Name != tc.name || b.ownsSpace != tc.owned || tc.down && b.skill.Path != "second" {
			t.Error(tc, b)
		}
	}
}
