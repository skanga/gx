package profile

import "testing"

func TestMCPRuleOrder(t *testing.T) {
	const alias = "mcp_fixture_read"
	rules := PermissionRules{
		{"mcp_fixture_*", "**", "deny"},
		{"mcp_fixture_re?d", "mcp_fixture_read", "allow"},
		{"mcp_fixture_read", "mcp_*", "deny"},
		{"mcp_fixture_read", "*", "ask"},
	}
	for i, want := range []struct {
		hidden bool
		action string
	}{
		{false, ""}, {true, "deny"}, {false, "allow"}, {true, "deny"}, {false, "ask"},
	} {
		if hidden, action := rules[:i].DenyAll(alias), rules[:i].Decision(alias, alias); hidden != want.hidden || action != want.action {
			t.Errorf("first %d rules: hidden=%t action=%q, want %+v", i, hidden, action, want)
		}
	}
	if !rules.DenyAll("mcp_fixture_write") || rules.DenyAll("mcp_other_read") {
		t.Fatal("tool permission pattern applied outside its scope")
	}
}

func TestPermissionTreeIncludesItsRoot(t *testing.T) {
	rules := PermissionRules{{"vision", "/images/**", "deny"}}
	for _, target := range []string{"/images", "/images/a", "/images/deep/b"} {
		if rules.Decision("vision", target) != "deny" {
			t.Errorf("tree missed %q", target)
		}
	}
	if rules.Decision("vision", "/images-old/a") != "" {
		t.Fatal("tree matched a sibling directory")
	}
}
