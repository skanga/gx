package permissions

import (
	"fmt"
	"strings"

	"gx/internal/profile"
)

func toolPermission(name string) string {
	switch name {
	case "bash":
		return "bash"
	case "edit", "write_file", "edit_file":
		return "edit"
	case "read", "read_file":
		return "read"
	case "glob", "list_files", "glob_files":
		return "glob"
	case "grep", "search", "grep_files":
		return "grep"
	case "skill", "install_skill":
		return "skill"
	case "terminal", "shell", "toolbox", "subagent", "web_search", "read_tool_result", "vision", "monitor", "ask_user_question":
		return name
	default:
		return ""
	}
}

func AllowRule(kind, pattern string) (profile.Rule, error) {
	return AllowRuleWithRegistry(kind, pattern, nil)
}

// AllowRuleWithRegistry resolves whole-tool grants against the current session.
func AllowRuleWithRegistry(kind, pattern string, registered func(string) bool) (profile.Rule, error) {
	if len(pattern) >= 2 && (pattern[0] == '"' || pattern[0] == '\'') && pattern[len(pattern)-1] == pattern[0] {
		pattern = pattern[1 : len(pattern)-1]
	}
	if pattern != "" {
		switch strings.ToLower(kind) {
		case "url":
			return profile.Rule{Permission: "url", Pattern: pattern, Action: "allow"}, nil
		case "web-fetch-domain":
			if domain, ok := profile.WebFetchDomainPattern(pattern); ok {
				return profile.Rule{Permission: "web_fetch", Pattern: domain, Action: "allow"}, nil
			}
			return profile.Rule{}, fmt.Errorf("expected an exact web-fetch domain")
		case "command":
			return profile.Rule{Permission: "bash", Pattern: pattern, Action: "allow"}, nil
		case "tool":
			perm := toolPermission(pattern)
			switch pattern {
			case "web_fetch":
				return profile.Rule{}, fmt.Errorf("web_fetch requires an exact web-fetch domain")
			case "read", "edit", "glob", "grep", "skill", "web_search":
				// Permission categories remain available without a tool registry.
			default:
				if registered != nil {
					if strings.ContainsAny(pattern, "*?") || strings.TrimSpace(pattern) != pattern || !registered(pattern) {
						return profile.Rule{}, fmt.Errorf("unknown tool")
					}
					if perm == "" {
						perm = pattern
					}
				}
			}
			if perm != "" {
				return profile.Rule{Permission: perm, Pattern: "*", Action: "allow"}, nil
			}
		}
	}
	return profile.Rule{}, fmt.Errorf("expected command, tool, url, or web-fetch-domain followed by a pattern")
}

// CommandRule applies the static command grammar before selecting the last
// matching rule. A wildcard that cannot authorize a compound command must
// not mask an earlier denial. Only workspace commands can reuse an allow.
func CommandRule(rules profile.PermissionRules, root, cwd, command string) profile.Rule {
	for i := len(rules) - 1; i >= 0; i-- {
		r := rules[i]
		if r.Action == "allow" && (!within(root, cwd) || !commandMatches(r.Pattern, command)) {
			continue
		}
		one := rules[i : i+1]
		if one.MatchingRule("run_command", "bash", command).Action != "" {
			return r
		}
		// Keep restrictions on shell itself, but a tool visibility rule
		// must not grant permission to run arbitrary commands.
		if r.Action != "allow" && one.Decision("shell", command) != "" {
			return r
		}
	}
	return profile.Rule{}
}

func RuleText(r profile.Rule) string {
	return fmt.Sprintf("%s %s %q", r.Action, r.Permission, r.Pattern)
}
