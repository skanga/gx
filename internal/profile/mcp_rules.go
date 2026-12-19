package profile

import (
	"encoding/json"
	"fmt"
	"strings"
)

// Permission names and targets use fx's byte-oriented * and ? wildcards.
func matchPermission(pattern, value string) bool {
	p, i, star, retry := 0, 0, -1, 0
	for i < len(value) {
		switch {
		case p < len(pattern) && pattern[p] == '*':
			star, retry = p, i
			p++
		case p < len(pattern) && (pattern[p] == '?' || pattern[p] == value[i]):
			p++
			i++
		case star >= 0:
			retry++
			p, i = star+1, retry
		default:
			return false
		}
	}
	return strings.Trim(pattern[p:], "*") == ""
}

type PermissionRules []Rule

// Decision returns the last rule that matches both the tool and target.
func (rules PermissionRules) Decision(tool, target string) string {
	return rules.MatchingRule(tool, tool, target).Action
}

// MatchingRule returns the last applicable rule, or the zero value.
func (rules PermissionRules) MatchingRule(tool, permission, target string) Rule {
	for i := len(rules) - 1; i >= 0; i-- {
		r := rules[i]
		if !ruleNamesTool(r.Permission, tool, permission) {
			continue
		}
		// A literal directory tree pattern also matches the directory itself.
		dir, tree := strings.CutSuffix(r.Pattern, "/**")
		if matchPermission(r.Pattern, target) || (tree && dir != "" && target == dir) {
			return r
		}
	}
	return Rule{}
}

// WebFetchPattern validates stored web_fetch rules for both /allowlist and
// matching. Only restrictive rules can use wildcards or a noncanonical host.
func WebFetchPattern(pattern, action string) (string, bool) {
	if action == "allow" {
		canonical, ok := WebFetchDomainPattern(pattern)
		return pattern, ok && canonical == pattern
	}
	if pattern == "*" {
		return pattern, true
	}
	host, ok := strings.CutPrefix(pattern, "domain:")
	if len(host) > 1 {
		host = strings.TrimSuffix(host, ".")
	}
	if !ok || len(host) > 253 {
		return "", false
	}
	// fx folds ASCII bytes only. Unicode lowercasing can change a hostname.
	b := []byte(host)
	for i, c := range b {
		if c >= 'A' && c <= 'Z' {
			b[i] += 'a' - 'A'
		}
	}
	return "domain:" + string(b), true
}

// WebFetchDecision restricts reusable allows to one canonical domain.
func (rules PermissionRules) WebFetchDecision(target string) string {
	if canonical, ok := WebFetchDomainPattern(target); !ok || canonical != target {
		return ""
	}
	for i := len(rules) - 1; i >= 0; i-- {
		r := rules[i]
		if r.Action == "allow" {
			if r.Permission == "web_fetch" && r.Pattern == target {
				return "allow"
			}
			continue
		}
		if !matchPermission(r.Permission, "web_fetch") {
			continue
		}
		if pattern, ok := WebFetchPattern(r.Pattern, r.Action); ok && matchPermission(pattern, target) {
			return r.Action
		}
	}
	return ""
}

func ruleNamesTool(pattern, tool, permission string) bool {
	return matchPermission(pattern, tool) || (permission != tool && matchPermission(pattern, permission))
}

func (rules PermissionRules) DenyAll(tool string) bool {
	return rules.denyAllFor(tool, tool)
}

// HidesBuiltin applies both the tool name and its permission category. Web
// fetch always checks the requested domain at call time.
func (rules PermissionRules) HidesBuiltin(tool string) bool {
	if tool == "web_fetch" {
		return false
	}
	tool, permission := builtinRuleNames(tool)
	return rules.denyAllFor(tool, permission)
}

func builtinRuleNames(tool string) (string, string) {
	switch tool {
	case "read_file":
		return tool, "read"
	case "write_file", "edit_file":
		return tool, "edit"
	case "glob_files", "list_files":
		return "glob_files", "glob"
	case "grep_files", "search":
		return "grep_files", "grep"
	case "install_skill":
		return tool, "skill"
	}
	return tool, tool
}

func (rules PermissionRules) BuiltinDecision(tool, target string) string {
	name, permission := builtinRuleNames(tool)
	return rules.MatchingRule(name, permission, target).Action
}

func (rules PermissionRules) denyAllFor(tool, permission string) bool {
	for i := len(rules) - 1; i >= 0; i-- {
		r := rules[i]
		if !ruleNamesTool(r.Permission, tool, permission) || r.Pattern == "" || strings.Trim(r.Pattern, "*") != "" {
			continue
		}
		if r.Action != "deny" {
			return false
		}
		for _, later := range rules[i+1:] {
			if later.Action != "deny" && ruleNamesTool(later.Permission, tool, permission) && rules.MatchingRule(tool, permission, later.Pattern).Action != "deny" {
				return false
			}
		}
		return true
	}
	return false
}

// EffectivePermissionRules reads the user's ordered permission settings. A workspace
// entry replaces the profile setting. The gx allowlist remains the fallback.
func EffectivePermissionRules(storage, launchDir, repo string) (PermissionRules, error) {
	layers, err := readPermissionLayers(storage, launchDir)
	if err != nil {
		return nil, err
	}
	rules, _, err := permissionScope(storage, repo, "effective", layers)
	return rules, err
}

// AllowlistView reports which rules are visible in this scope and whether
// workspace rules take precedence over a populated global scope.
func AllowlistView(storage, launchDir, repo, scope string) (rules PermissionRules, shadowed bool, err error) {
	layers, err := readPermissionLayers(storage, launchDir)
	if err != nil {
		return nil, false, err
	}
	rules, origin, err := permissionScope(storage, repo, scope, layers)
	if err != nil || scope == "workspace" {
		return rules, false, err
	}
	if scope == "global" && len(rules) != 0 {
		_, origin, err = permissionScope(storage, repo, "effective", layers)
		return rules, origin == "workspace", err
	}
	if scope == "effective" && origin == "workspace" {
		global, _, err := permissionScope(storage, repo, "global", layers)
		return rules, len(global) > 0, err
	}
	return rules, false, nil
}

func permissionScope(storage, repo, scope string, layers permissionLayers) (PermissionRules, string, error) {
	// Validate the profile before applying a workspace replacement. An
	// invalid global policy must not disappear behind a local allow.
	var selected PermissionRules
	var source string
	for i, origin := range []string{"global", "workspace"} {
		if raw := layers[i]["permission"]; raw != nil && (scope == "effective" || scope == origin) {
			rules, err := parsePermissionRules(raw)
			if err != nil {
				return nil, origin, err
			}
			selected, source = rules, origin
		}
	}
	if source != "" {
		return selected, source, nil
	}
	return legacyRuleScope(storage, repo, scope)
}

func trimPermissionKey(s string) string { return strings.Trim(s, " \t\r\n") }

func parsePermissionRules(raw json.RawMessage) (PermissionRules, error) {
	var rules PermissionRules
	add := func(name, pattern string, raw json.RawMessage) error {
		var action string
		if err := json.Unmarshal(raw, &action); err != nil {
			return fmt.Errorf("invalid permission action for %q", name)
		}
		action = permissionLabel(action)
		if action != "deny" && action != "allow" && action != "ask" {
			return fmt.Errorf("invalid permission action for %q", name)
		}
		rules = append(rules, Rule{Permission: name, Pattern: trimPermissionKey(pattern), Action: action})
		return nil
	}
	if len(raw) > 0 && raw[0] == '"' {
		err := add("*", "*", raw)
		return rules, err
	}
	entries, err := modMembers(raw)
	if err != nil {
		return nil, fmt.Errorf("permission: %w", err)
	}
	for _, entry := range entries {
		name := trimPermissionKey(entry.name)
		if name == "" {
			return nil, fmt.Errorf("empty permission name")
		}
		if entry.raw[0] == '"' {
			if err := add(name, "*", entry.raw); err != nil {
				return nil, err
			}
			continue
		}
		targets, err := modMembers(entry.raw)
		if err != nil {
			return nil, fmt.Errorf("permission %q: %w", name, err)
		}
		for _, target := range targets {
			if err := add(name, target.name, target.raw); err != nil {
				return nil, err
			}
		}
	}
	return rules, nil
}
