package profile

import (
	"strings"
	"testing"
)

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

func TestBuiltinVisibilityByPermissionAndName(t *testing.T) {
	rules := PermissionRules{{"edit", "*", "deny"}, {"write_file", "notes/**", "ask"}, {"glob", "**", "deny"}, {"web_fetch", "*", "deny"}, {"shell", "", "deny"}}
	for _, name := range []string{"edit_file", "glob_files", "list_files"} {
		if !rules.HidesBuiltin(name) {
			t.Errorf("expected %s to be hidden", name)
		}
	}
	for _, name := range []string{"write_file", "read_file", "web_fetch", "shell"} {
		if rules.HidesBuiltin(name) {
			t.Errorf("unexpectedly hid %s", name)
		}
	}
}

func TestWebFetchDecisionRequiresCanonicalTarget(t *testing.T) {
	rules := PermissionRules{{"*", "*", "deny"}}
	for _, target := range []string{"", "example.com", "domain:Example.com", "domain:example.com.", "domain:*.com", "domain:example.com:443"} {
		if got := rules.WebFetchDecision(target); got != "" {
			t.Errorf("decision for %q = %q", target, got)
		}
	}
}

func TestWebFetchDomainRuleOrder(t *testing.T) {
	rules := PermissionRules{
		{"*", "*", "deny"},
		{"web_fetch", "domain:example.com", "allow"},
		{"web_*", "domain:EXAMPLE.*.", "ask"},
		{"web_fetch", "domain:*.com", "allow"},
		{"web_fetch", "domain:EXAMPLE.COM", "allow"},
		{"web_fetch", "domain:K.com", "deny"},
	}
	for target, want := range map[string]string{"domain:example.com": "ask", "domain:other.com": "deny"} {
		if got := rules.WebFetchDecision(target); got != want {
			t.Errorf("%q = %q, want %q", target, got, want)
		}
	}
	if got := rules[5:].WebFetchDecision("domain:k.com"); got != "" {
		t.Errorf("non-ASCII pattern matched ASCII host: %q", got)
	}
	if got := rules[:2].WebFetchDecision("domain:example.com"); got != "allow" {
		t.Errorf("exact allow = %q", got)
	}
}

func TestWebFetchPatternWarningBoundaries(t *testing.T) {
	long := "domain:" + strings.Repeat("a", 253)
	for _, tc := range []struct {
		pattern, action string
		valid           bool
	}{
		{long + ".", "deny", true},
		{long + "a", "deny", false},
		{"*", "allow", false},
		{"*", "ask", true},
		{"domain:EXAMPLE.*", "ask", true},
		{"domain:Example.com", "allow", false},
		{"example.com", "deny", false},
		{"domain:example.com", "allow", true},
	} {
		if _, ok := WebFetchPattern(tc.pattern, tc.action); ok != tc.valid {
			t.Errorf("%s %q valid = %t", tc.action, tc.pattern, ok)
		}
	}
}
