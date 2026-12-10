package terminal

import (
	"fmt"
	"slices"
	"strings"
	"unicode"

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

func (t *Terminal) printRules(scope string) error {
	rules, err := profile.Rules(t.Storage, t.Repo, scope)
	if err != nil {
		return err
	}
	if len(rules) == 0 {
		t.print("Configured rules: (none)\n")
		return nil
	}
	t.print("Configured rules (" + scope + "):\n")
	for _, r := range rules {
		t.print("  " + permissions.RuleText(r) + "\n")
	}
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
		return t.printRules(rest)
	}
	scope := "workspace"
	if op == "workspace" || op == "global" {
		scope = op
		op, rest = nextWord(rest)
		op = strings.ToLower(op)
	}
	var edit func([]profile.Rule) []profile.Rule
	switch op {
	case "add", "remove":
		kind, pattern := nextWord(rest)
		rule, err := parseAllowlistRule(kind, pattern)
		if err != nil {
			return err
		}
		edit = func(rules []profile.Rule) []profile.Rule {
			index := slices.Index(rules, rule)
			if op == "add" && index < 0 {
				return append(rules, rule)
			}
			if op == "remove" && index >= 0 {
				return slices.Delete(rules, index, index+1)
			}
			return rules
		}
	case "reset":
		group := strings.ToLower(rest)
		switch group {
		case "commands", "tools", "urls", "web-fetch-domains":
			group = strings.TrimSuffix(group, "s")
		case "command", "tool", "url", "web-fetch-domain", "all":
		default:
			return fmt.Errorf("usage: /allowlist reset commands|tools|urls|web-fetch-domains|all")
		}
		edit = func(rules []profile.Rule) []profile.Rule {
			return slices.DeleteFunc(rules, func(r profile.Rule) bool {
				if group == "all" {
					return true
				}
				switch r.Permission {
				case "bash":
					return group == "command"
				case "web_fetch":
					return group == "web-fetch-domain"
				case "url":
					return group == "url"
				default:
					return group == "tool"
				}
			})
		}
	default:
		return fmt.Errorf("usage: /allowlist [view [effective|workspace|global]|[workspace|global] add|remove|reset ...]")
	}
	if err := profile.UpdateRules(t.Storage, t.Repo, scope, edit); err != nil {
		return err
	}
	return t.printRules(scope)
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
		options = "read_file write_file edit_file list_files search skill terminal"
	case "reset":
		options = "commands tools urls web-fetch-domains all"
	}
	for _, option := range strings.Fields(options) {
		if strings.HasPrefix(option, prefix) {
			m.items = append(m.items, slashCommand{name: option})
		}
	}
}
