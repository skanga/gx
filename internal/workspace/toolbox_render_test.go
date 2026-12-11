package workspace

import (
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestToolboxMenuByteLimitsMatchFX(t *testing.T) {
	var skills []Skill
	for i := 0; i < 70; i++ {
		skills = append(skills, Skill{Name: fmt.Sprintf("skill-%d", i), Description: "Review  <tag> changes in café. Then report."})
	}
	// SHA-256 of fx renderBounded on the same catalog, including its trailing newline.
	for _, tc := range []struct {
		limit  int
		digest string
	}{
		{32768, "0eb8e90debe89526992eae8955a8cb03da06d65004f8068a0664c91f49011931"},
		{2800, "0f38f02ae5ad7e0fa100a3bdb0247910802dc6d295d1b1874639f2f53eecbc9c"},
		{1600, "b88f9bf1557dfe09d549e443d2d8b039268c17be297c92195e4dc112a0e63021"},
		{850, "ab15a5b4b84abb29f35d4e81e46968b1e67ebe5951c3641e92a79ceaa9411d93"},
		{678, "c218123c2ba1642bddf2af269c088afd716d2960343d61a1e77adf539e658a3e"},
		{17, "7f9fabe2c09825b579aef5c0cbef1b542cb054945cf078277d78042e47168001"},
		{0, "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"},
	} {
		w := Workspace{ContextLimits: ContextLimits{skillCatalog: {bytes: tc.limit, source: "command line"}}}
		menu, notices := w.InitialToolboxMenu(0, skills, nil, nil)
		if digest := fmt.Sprintf("%x", sha256.Sum256([]byte(menu))); digest != tc.digest {
			t.Fatalf("budget %d: got digest %s, menu %q", tc.limit, digest, menu)
		}
		if (len(notices) > 0) != (tc.limit < 32768) {
			t.Fatalf("budget %d: notices %q", tc.limit, notices)
		}
	}
}
func TestToolboxMenuSharedSkillLocations(t *testing.T) {
	w := Workspace{ContextLimits: ContextLimits{skillDescription: {bytes: 5, source: "command line"}}}
	menu, notices := w.InitialToolboxMenu(0, []Skill{{Name: "test", Path: "first", Description: "<abc"}, {Name: "test", Path: "second", Description: "second version"}}, []string{"mcp"}, nil)
	for _, want := range []string{"- test (open as first): &lt;a\n", "- test (open as second): secon\n", "MCP servers\n- mcp\n", "gx mcp call TOOL_NAME"} {
		if !strings.Contains(menu, want) {
			t.Fatal(menu)
		}
	}
	if len(notices) != 1 || !strings.Contains(notices[0], "shortened: 2") {
		t.Fatal(notices)
	}
}

func TestDiscoveryWarningCountsRootsAndCandidates(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	repo := t.TempDir()
	w, err := Open(repo, filepath.Join(home, "auth.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "skills"), []byte("unreadable as a directory"), 0600); err != nil {
		t.Fatal(err)
	}
	broken := filepath.Join(repo, ".gx", "skills", "broken")
	if err := os.MkdirAll(broken, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(broken, "SKILL.md"), []byte("---\ndescription: incomplete\n"), 0600); err != nil {
		t.Fatal(err)
	}
	_, d, release := w.DiscoverSkillsPinned()
	defer release()
	if got := d.MenuWarning(); got != "<skill_discovery_warning skipped_candidate_count=\"1\" incomplete_root_count=\"1\" missing_from_incomplete_roots=\"unknown\" />\n" {
		t.Fatalf("marker = %q", got)
	}
}
