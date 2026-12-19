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

func TestPermissionLabelsAndLiteralWhitespace(t *testing.T) {
	root, repo := t.TempDir(), t.TempDir()
	settings := `{"permission":{"read":"DeNy","edit":"AlLow","bash":{"pwd":"ALLOW","echo *":"aSk"},"glob":{"\u00a0*\u00a0":"allow"}}}`
	if err := os.WriteFile(filepath.Join(root, SettingsFile), []byte(settings), 0600); err != nil {
		t.Fatal(err)
	}
	rules, err := EffectivePermissionRules(root, repo, repo)
	if err != nil || rules.Decision("glob", "file") != "" || rules.Decision("read", "x") != "deny" || rules.Decision("edit", "x") != "allow" || rules.Decision("bash", "echo hi") != "ask" {
		t.Fatal(rules, err)
	}
	count, err := EditAllowlistWithCount(root, repo, repo, "global", "reset", Rule{}, "all")
	if err != nil || count != 3 {
		t.Fatal(count, err)
	}
	rules, err = EffectivePermissionRules(root, repo, repo)
	if err != nil || !slices.Equal(rules, PermissionRules{{"read", "*", "deny"}, {"bash", "echo *", "ask"}}) {
		t.Fatal(rules, err)
	}
	for _, bad := range []string{" deny", "allow ", "asK", "aſk", "accept", ""} {
		if _, err := parsePermissionRules([]byte(fmt.Sprintf("%q", bad))); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
}

func TestPermissionSettingsUseExactKeysAndValidateBothScopes(t *testing.T) {
	root, repo := t.TempDir(), t.TempDir()
	write := func(data string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(root, SettingsFile), []byte(fmt.Sprintf(data, repo)), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write(`{"permission":"deny","PERMISSION":"allow","permission_mode":"ask","PERMISSION_MODE":"yolo","WORKSPACES":{%q:{"permission":"allow","permission_mode":"full-access"}}}`)
	if mode, err := WorkspacePermissionMode(root, repo); err != nil || mode != "ask" {
		t.Fatal(mode, err)
	}
	if rules, err := EffectivePermissionRules(root, repo, repo); err != nil || rules.Decision("read", "file") != "deny" {
		t.Fatal(rules, err)
	}
	write(`{"permission":"invalid","workspaces":{%q:{"permission":"allow"}}}`)
	if rules, err := EffectivePermissionRules(root, repo, repo); err == nil || len(rules) != 0 {
		t.Fatalf("accepted workspace grant over invalid profile: %v %v", rules, err)
	}
	write(`{"permission":"deny","workspaces":{%q:{"permission":{}}}}`)
	if rules, err := EffectivePermissionRules(root, repo, repo); err != nil || len(rules) != 0 {
		t.Fatal(rules, err)
	}
}
