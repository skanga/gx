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
