package profile

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestAllowlistEditsPreservePolicyOrder(t *testing.T) {
	root, repo := t.TempDir(), t.TempDir()
	path := filepath.Join(root, SettingsFile)
	if err := os.WriteFile(path, []byte(`{"permission":{"bash":"ask","read":"deny"}}`), 0600); err != nil {
		t.Fatal(err)
	}
	edit := func(rule Rule) error { return EditAllowlist(root, repo, repo, "global", "add", rule, "") }
	if err := edit(Rule{"bash", "!first", "allow"}); err != nil {
		t.Fatal(err)
	}
	results := make(chan error, 6)
	for i := range cap(results) {
		go func(i int) { results <- edit(Rule{"bash", fmt.Sprintf("echo %d", i), "allow"}) }(i)
	}
	for range cap(results) {
		if err := <-results; err != nil {
			t.Fatal(err)
		}
	}
	rules, err := EffectivePermissionRules(root, repo, repo)
	if err != nil || len(rules) != 9 || rules.Decision("bash", "!first") != "allow" || rules.Decision("bash", "other") != "ask" {
		t.Fatal(rules, err)
	}
	if err := EditAllowlist(root, repo, repo, "global", "reset", Rule{}, "all"); err != nil {
		t.Fatal(err)
	}
	rules, err = EffectivePermissionRules(root, repo, repo)
	if err != nil || !slices.Equal(rules, PermissionRules{{"bash", "*", "ask"}, {"read", "*", "deny"}}) {
		t.Fatal(rules, err)
	}
}

func TestLegacyAllowlistEditsStayEffective(t *testing.T) {
	root, repo := t.TempDir(), t.TempDir()
	if err := os.WriteFile(filepath.Join(root, RulesFile), []byte(`{"global":[{"permission":"bash","pattern":"pwd","action":"allow"}]}`), 0600); err != nil {
		t.Fatal(err)
	}
	nested := filepath.Join(repo, "nested")
	rule := Rule{"read", "*", "allow"}
	if err := EditAllowlist(root, nested, repo, "workspace", "add", rule, ""); err != nil {
		t.Fatal(err)
	}
	rules, err := EffectivePermissionRules(root, filepath.Join(repo, "sibling"), repo)
	if err != nil || !slices.Equal(rules, PermissionRules{rule}) {
		t.Fatal(rules, err)
	}
	if err := EditAllowlist(root, nested, repo, "workspace", "remove", rule, ""); err != nil {
		t.Fatal(err)
	}
	rules, err = EffectivePermissionRules(root, filepath.Join(repo, "sibling"), repo)
	if err != nil || !slices.Equal(rules, PermissionRules{{"bash", "pwd", "allow"}}) {
		t.Fatal(rules, err)
	}
	if _, err := os.Stat(filepath.Join(root, SettingsFile)); !os.IsNotExist(err) {
		t.Fatal(err)
	}
}
