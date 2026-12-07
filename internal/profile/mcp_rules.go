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
	for i := len(rules) - 1; i >= 0; i-- {
		r := rules[i]
		if !matchPermission(r.Permission, tool) {
			continue
		}
		// A literal directory tree pattern also matches the directory itself.
		dir, tree := strings.CutSuffix(r.Pattern, "/**")
		if matchPermission(r.Pattern, target) || (tree && dir != "" && target == dir) {
			return r.Action
		}
	}
	return ""
}

// WebFetchDecision restricts reusable allows to one canonical domain.
func (rules PermissionRules) WebFetchDecision(target string) string {
	for i := len(rules) - 1; i >= 0; i-- {
		r := rules[i]
		if r.Action == "allow" {
			if r.Permission == "web_fetch" && len(target) <= 260 && r.Pattern == target {
				return "allow"
			}
			continue
		}
		if !matchPermission(r.Permission, "web_fetch") {
			continue
		}
		if r.Pattern == "*" {
			return r.Action
		}
		host, ok := strings.CutPrefix(r.Pattern, "domain:")
		pattern := "domain:" + strings.ToLower(strings.TrimSuffix(host, "."))
		if ok && len(pattern) <= 260 && matchPermission(pattern, target) {
			return r.Action
		}
	}
	return ""
}

func (rules PermissionRules) DenyAll(tool string) bool {
	for i := len(rules) - 1; i >= 0; i-- {
		r := rules[i]
		if !matchPermission(r.Permission, tool) || strings.Trim(r.Pattern, "*") != "" {
			continue
		}
		if r.Action != "deny" {
			return false
		}
		for _, later := range rules[i+1:] {
			if later.Action != "deny" && matchPermission(later.Permission, tool) && rules.Decision(tool, later.Pattern) != "deny" {
				return false
			}
		}
		return true
	}
	return false
}

// EffectivePermissionRules reads the user's ordered permission settings. A workspace
// entry replaces the profile setting. The gx allowlist remains the fallback.
func EffectivePermissionRules(storage, repo string) (PermissionRules, error) {
	layers, err := readSettingsLayers(storage, repo)
	if err != nil {
		return nil, err
	}
	for i := len(layers) - 1; i >= 0; i-- {
		if raw := layers[i].Permission; raw != nil {
			return parsePermissionRules(raw)
		}
	}
	return Rules(storage, repo, "effective")
}

func parsePermissionRules(raw json.RawMessage) (PermissionRules, error) {
	var rules PermissionRules
	add := func(name, pattern string, raw json.RawMessage) error {
		var action string
		if json.Unmarshal(raw, &action) != nil || (action != "deny" && action != "allow" && action != "ask") {
			return fmt.Errorf("invalid permission action for %q", name)
		}
		rules = append(rules, Rule{Permission: name, Pattern: strings.TrimSpace(pattern), Action: action})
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
		name := strings.TrimSpace(entry.name)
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
