package terminal

import (
	"bytes"
	"strings"
	"testing"

	"gx/internal/agent"
	"gx/internal/model"
	"gx/internal/profile"
	"gx/internal/workspace"
)

func TestAllowlistChangeEscapesTerminalControls(t *testing.T) {
	for _, tc := range []struct {
		permission, pattern, want string
	}{
		{"bash", "make \u202ex", `added command: "make \u{202e}x" (scope=global)`},
		{"url", "https://h/\x1b[2J", `added url: "https://h/\x1b[2J" (scope=global)`},
		{"mcp_x\x1b]0;t\x07", "src/\u009b31m**", `added mcp allow mcp_x\x1b]0;t\x07: "src/\u{009b}31m**" (scope=global)`},
		{"read", "*", `added tool read: "*" (scope=global)`},
	} {
		rule := profile.Rule{Permission: tc.permission, Pattern: tc.pattern, Action: "allow"}
		if got := allowlistChange("global", "add", "", rule, 0); got != tc.want {
			t.Errorf("got %q, want %q", got, tc.want)
		}
	}
}

func TestAllowlistUsesActiveRegistry(t *testing.T) {
	var out bytes.Buffer
	host := &agent.HostTools{Tools: []model.Tool{{Name: "provider_custom"}}}
	term := Terminal{Agent: &agent.Agent{HostTools: host}, Repo: t.TempDir(), Storage: t.TempDir(), Out: &out}
	if err := term.allowlist("add tool provider_custom"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), `added tool provider_custom: "*" (scope=workspace)`) {
		t.Fatal(out.String())
	}
	host.Tools = nil
	if err := term.allowlist("remove tool provider_custom"); err == nil || !strings.Contains(err.Error(), "usage: /allowlist remove") {
		t.Fatalf("inactive tool: %v", err)
	}
	rules, err := profile.EffectivePermissionRules(term.Storage, term.launchDirectory(), term.Repo)
	if err != nil || len(rules) != 1 || rules[0] != (profile.Rule{Permission: "provider_custom", Pattern: "*", Action: "allow"}) {
		t.Fatal(rules, err)
	}
	for _, name := range []string{"read", "edit", "glob", "grep", "skill", "web_search"} {
		if _, err := term.parseAllowlistRule("tool", name); err != nil {
			t.Fatal(name, err)
		}
	}
	host.Tools = []model.Tool{{Name: "web_fetch"}, {Name: "unsafe*"}}
	for _, name := range []string{"web_fetch", "unsafe*", "web_search current news", "memory", "read_file"} {
		if _, err := term.parseAllowlistRule("tool", name); err == nil {
			t.Fatalf("accepted %q", name)
		}
	}
	term.Agent.HostTools = nil
	term.Agent.Workspace = &workspace.Workspace{}
	for name, want := range map[string]string{"read_file": "read", "edit_file": "edit", "subagent": "subagent", "install_skill": "skill"} {
		if rule, err := term.parseAllowlistRule("tool", name); err != nil || rule.Permission != want {
			t.Fatal(name, rule, err)
		}
	}
}
