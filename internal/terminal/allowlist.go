package terminal

import (
	"fmt"
	"strings"
	"unicode"

	"gx/internal/gateway"
	"gx/internal/permissions"
	"gx/internal/profile"
)

func nextWord(line string) (string, string) {
	line = strings.TrimSpace(line)
	i := strings.IndexFunc(line, unicode.IsSpace)
	if i < 0 {
		return line, ""
	}
	return line[:i], strings.TrimSpace(line[i:])
}

func (t *Terminal) printRules() error {
	rules, err := profile.EffectivePermissionRules(t.Storage, t.preferenceDirectory(), t.Repo)
	if err != nil {
		return err
	}
	if len(rules) == 0 {
		t.print("Configured rules: (none)\n")
		return nil
	}
	t.print("Configured rules (effective):\n")
	for _, r := range rules {
		t.print("  " + gateway.SafeLine(permissions.RuleText(r)) + "\n")
	}
	return nil
}

func (t *Terminal) showAllowlist(scope string) error {
	rules, shadowed, err := profile.AllowlistView(t.Storage, t.preferenceDirectory(), t.Repo, scope)
	if err != nil {
		return err
	}
	var tools []string
	byTool := make(map[string][]string)
	var commands, urls, domains []string
	malformed := 0
	for _, rule := range rules {
		if rule.Permission == "web_fetch" {
			if rule.Action == "allow" {
				if canonical, ok := profile.WebFetchDomainPattern(rule.Pattern); !ok || canonical != rule.Pattern {
					malformed++
				} else {
					domains = append(domains, rule.Pattern)
				}
			} else if rule.Pattern != "*" && (!strings.HasPrefix(rule.Pattern, "domain:") || len(strings.TrimSuffix(rule.Pattern, ".")) > 260) {
				malformed++
			}
			continue
		}
		if rule.Action != "allow" {
			continue
		}
		pattern := gateway.SafeLine(rule.Pattern)
		switch rule.Permission {
		case "bash":
			commands = append(commands, pattern)
		case "url":
			urls = append(urls, pattern)
		default:
			if _, exists := byTool[rule.Permission]; !exists {
				tools = append(tools, rule.Permission)
			}
			switch rule.Permission {
			case "edit", "read", "glob", "grep":
				if pattern == "*" {
					pattern = "workspace"
				}
			}
			byTool[rule.Permission] = append(byTool[rule.Permission], pattern)
		}
	}
	var lines []string
	if len(tools) > 0 {
		lines = append(lines, "  tools:")
		for _, name := range tools {
			lines = append(lines, "    "+gateway.SafeLine(name)+": "+strings.Join(byTool[name], ", "))
		}
	}
	for _, section := range []struct {
		name     string
		patterns []string
	}{{"commands", commands}, {"urls", urls}, {"web-fetch domains", domains}} {
		if len(section.patterns) > 0 {
			lines = append(lines, "  "+section.name+":", "    "+strings.Join(section.patterns, ", "))
		}
	}
	body := scope + " persistent allow rules:"
	if len(lines) == 0 {
		body += " (none)"
	} else {
		body += "\n" + strings.Join(lines, "\n")
	}
	if shadowed {
		body += "\nglobal rules are shadowed by workspace settings"
	}
	if malformed > 0 {
		noun := "rules"
		if malformed == 1 {
			noun = "rule"
		}
		body += fmt.Sprintf("\nignored %d malformed web_fetch %s; expected domain:<canonical-hostname>", malformed, noun)
	}
	t.print(body + "\n")
	return nil
}

func (t *Terminal) allowlist(line string) error {
	op, rest := nextWord(line)
	op = strings.ToLower(op)
	if op == "" || op == "view" {
		rest = strings.ToLower(rest)
		if rest == "" {
			rest = "effective"
		}
		if rest != "effective" && rest != "workspace" && rest != "global" {
			return fmt.Errorf("usage: /allowlist view [effective|workspace|global]")
		}
		return t.showAllowlist(rest)
	}
	scope := "workspace"
	if op == "workspace" || op == "global" {
		scope = op
		op, rest = nextWord(rest)
		op = strings.ToLower(op)
	}
	var rule profile.Rule
	var group string
	switch op {
	case "add", "remove":
		kind, pattern := nextWord(rest)
		var err error
		rule, err = parseAllowlistRule(kind, pattern)
		if err != nil {
			return err
		}
	case "reset":
		group = strings.ToLower(rest)
		switch group {
		case "commands", "tools", "urls", "web-fetch-domains":
			group = strings.TrimSuffix(group, "s")
		case "command", "tool", "url", "web-fetch-domain", "all":
		default:
			return fmt.Errorf("usage: /allowlist reset commands|tools|urls|web-fetch-domains|all")
		}
	default:
		return fmt.Errorf("usage: /allowlist [view [effective|workspace|global]|[workspace|global] add|remove|reset ...]")
	}
	if err := profile.EditAllowlist(t.Storage, t.preferenceDirectory(), t.Repo, scope, op, rule, group); err != nil {
		return err
	}
	return t.showAllowlist(scope)
}

func parseAllowlistRule(kind, pattern string) (profile.Rule, error) {
	if !strings.EqualFold(kind, "mcp") {
		return permissions.AllowRule(kind, pattern)
	}
	action, rest := nextWord(pattern)
	name, target := nextWord(rest)
	if !strings.HasPrefix(name, "mcp_") || (action != "allow" && action != "ask" && action != "deny") {
		return profile.Rule{}, fmt.Errorf("expected mcp allow|ask|deny <mcp_tool_pattern> [target_pattern]")
	}
	if target == "" {
		target = "*"
	}
	return profile.Rule{Permission: name, Pattern: target, Action: action}, nil
}

// Only the word under the cursor is displayed. Earlier words form the prefix
// that is restored when a selection replaces the draft.
func (m *slashMenu) allowlistArguments(query string) {
	parent, prefix := "", strings.ToLower(query)
	if i := strings.LastIndexAny(prefix, " \t"); i >= 0 {
		parent = strings.Join(strings.Fields(prefix[:i]), " ")
		prefix = prefix[i+1:]
	}
	if parent != "" {
		m.command += " " + parent
	}
	scope, action, _ := strings.Cut(parent, " ")
	scoped := scope == "global" || scope == "workspace"
	if !scoped {
		action = parent
	}
	var options string
	switch action {
	case "":
		options = "add remove reset"
		if !scoped {
			options = "view add remove reset workspace global"
		}
		m.moreArguments = true
	case "view":
		if !scoped {
			options = "effective workspace global"
		}
	case "add", "remove":
		options = "command tool url web-fetch-domain mcp"
		m.moreArguments = true
	case "add mcp", "remove mcp":
		options = "allow ask deny"
		m.moreArguments = true
	case "add tool", "remove tool":
		options = "read_file write_file edit_file glob_files grep_files skill install_skill subagent"
	case "reset":
		options = "commands tools urls web-fetch-domains all"
	}
	for _, option := range strings.Fields(options) {
		if strings.HasPrefix(option, prefix) {
			m.items = append(m.items, slashCommand{name: option})
		}
	}
}
