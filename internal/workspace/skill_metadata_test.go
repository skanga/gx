package workspace

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gx/internal/model"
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

func TestSkillDiscoveryReportsMalformedNeighbor(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("USERPROFILE", os.Getenv("HOME"))
	w := testWorkspace(t)
	put(t, w, "skills/broken/SKILL.md", "---\ndescription: missing name\n---\n")
	put(t, w, "skills/valid/SKILL.md", "---\nname: valid\n---\nUsable instructions")
	catalog, notes := w.DiscoverSkills()
	if len(catalog) != 1 || len(notes) != 1 || !strings.Contains(notes[0], "broken") || !strings.Contains(notes[0], "(missing_name)") {
		t.Fatalf("catalog %v diagnostics %v", catalog, notes)
	}
	var notice string
	w.SkillDiagnostic = func(s string) { notice = s }
	body, _, err := w.ExplicitSkillContext(context.Background(), "run it", catalog, catalog, nil)
	if err != nil || notice != notes[0] || !strings.Contains(body, `<skill_discovery_warning details="context_notice" />`) || !strings.Contains(body, "Usable instructions") || strings.Contains(body, notes[0]) {
		t.Fatalf("body %q notice %q error %v", body, notice, err)
	}
	notice = ""
	w.MaxToolResultBytes = 16
	_, err = w.prepareSkill(model.Call{Arguments: `{"name":"broken"}`}, nil)
	if err == nil || err.Error() != discoveryMarker[:16] || notice != notes[0] {
		t.Fatalf("missing skill: %v notice %q", err, notice)
	}

	put(t, w, "skills/second/SKILL.md", "Other instructions.")
	catalog, _ = w.DiscoverSkills()
	calls := 0
	w.SkillDiagnostic = func(string) { calls++ }
	body, _, err = w.ExplicitSkillContext(context.Background(), "apply both", catalog, catalog, nil)
	if err != nil || calls != 1 || strings.Count(body, discoveryMarker) != 2 {
		t.Fatalf("multiple bindings: %q, %d notices, %v", body, calls, err)
	}

}

func TestSkillMetadataDiagnosticCauses(t *testing.T) {
	for _, tc := range []struct{ header, cause string }{
		{"description: no name", "missing_name"},
		{"name: ../bad", "invalid_name"},
		{"name: " + strings.Repeat("x", 257), "name_too_long"},
		{"name: a\nname: b", "duplicate_recognized_key"},
		{"name: 'foo", "malformed_quote"},
		{"name: x\ndescription: |2", "unsupported_multiline"},
		{"name: x\ndescription: >\n  bad\xff", "invalid_utf8"},
		{"name: x\ndescription: a\n  a\x01", "control_byte"},
		{"name: ../bad\nname: fine", "duplicate_recognized_key"},
	} {
		_, _, cause := inspectSkillMetadata(strings.NewReader("---\n"+tc.header+"\n---\n"), "fallback")
		if cause != tc.cause {
			t.Errorf("%q: got %q want %q", tc.header, cause, tc.cause)
		}
	}
}
