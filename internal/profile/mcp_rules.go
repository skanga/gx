package profile

import "strings"

// MCP permission names and targets use fx's byte-oriented * and ? wildcards.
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

type MCPRules []Rule

// Decision returns the last rule that matches both the prefixed tool and target.
func (rules MCPRules) Decision(tool, target string) string {
	for i := len(rules) - 1; i >= 0; i-- {
		r := rules[i]
		if matchPermission(r.Permission, tool) && matchPermission(r.Pattern, target) {
			return r.Action
		}
	}
	return ""
}

func (rules MCPRules) DenyAll(tool string) bool {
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
