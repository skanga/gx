package workspace

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestFXSkillFrontmatter(t *testing.T) {
	raw, err := os.ReadFile("testdata/skill-frontmatter.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct {
		Label, Source     string
		Name, Description *string
	}
	if err = json.Unmarshal(raw, &cases); err != nil {
		t.Fatal(err)
	}
	for _, tc := range cases {
		t.Run(tc.Label, func(t *testing.T) {
			name, desc, ok := readSkillMetadata(strings.NewReader(tc.Source), "fallback")
			if ok != (tc.Name != nil) || ok && (name != *tc.Name || desc != *tc.Description) {
				t.Fatalf("name %q description %q valid %v", name, desc, ok)
			}
		})
	}
}

func TestSkillFrontmatterBounds(t *testing.T) {
	const prefix = "---\nname: bound\ndescription: "
	const suffix = "\n---\n"
	n := maxSkillHeader - len(prefix) - len(suffix)
	for _, extra := range []int{0, 1} {
		text := prefix + strings.Repeat("x", n+extra) + suffix + "body"
		_, _, ok := readSkillMetadata(strings.NewReader(text), "fallback")
		if ok != (extra == 0) {
			t.Fatalf("header size %d accepted %v", maxSkillHeader+extra, ok)
		}
	}
	name, _, ok := readSkillMetadata(strings.NewReader(strings.Repeat("x", maxSkillHeader+1)), "fallback")
	if !ok || name != "fallback" {
		t.Fatal("long body without frontmatter lost its directory name")
	}
	for _, value := range []string{"bad\xff", "bad\x00"} {
		_, _, ok := readSkillMetadata(strings.NewReader(prefix+"|\n  "+value+suffix), "fallback")
		if ok {
			t.Errorf("accepted %q", value)
		}
	}
}

func TestInstalledSkillUsesResolvedDescription(t *testing.T) {
	w := testWorkspace(t)
	const doc = "---\nname: layout-test\ndescription: |\n  First line.\n  Second line.\n---\nAn instruction."
	put(t, w, "pack/layout/SKILL.md", doc)
	if _, err := w.InstallLocalSkills(context.Background(), filepath.Join(w.Root, "pack"), "layout-test"); err != nil {
		t.Fatal(err)
	}
	for _, s := range w.SkillCatalog() {
		if s.Name != "layout-test" {
			continue
		}
		if s.Description != "First line.\nSecond line.\n" || s.MenuDescription != "First line." {
			t.Fatalf("catalog entry: %+v", s)
		}
		menu, _ := w.InitialToolboxMenu(0, []Skill{s}, nil, nil)
		if !strings.Contains(menu, "- layout-test: First line.\n") || strings.Contains(menu, "Second line.") {
			t.Fatalf("toolbox menu %q", menu)
		}
		return
	}
	t.Fatal("installed skill missing from discovery")
}
