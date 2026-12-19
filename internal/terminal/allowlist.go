package terminal

import (
	"fmt"
	"strings"
	"unicode"

	"gx/internal/gateway"
	"gx/internal/model"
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
	rules, err := profile.EffectivePermissionRules(t.Storage, t.launchDirectory(), t.Repo)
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
	rules, shadowed, err := profile.AllowlistView(t.Storage, t.launchDirectory(), t.Repo, scope)
	if err != nil {
		return err
	}
	var tools []string
	byTool := make(map[string][]string)
	var commands, urls, domains []string
	malformed := 0
	for _, rule := range rules {
		if rule.Permission == "web_fetch" {
			if _, ok := profile.WebFetchPattern(rule.Pattern, rule.Action); !ok {
				malformed++
			} else if rule.Action == "allow" {
				domains = append(domains, rule.Pattern)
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
		rule, err = t.parseAllowlistRule(kind, pattern)
		if err != nil && !strings.EqualFold(kind, "mcp") {
			return fmt.Errorf("usage: /allowlist %s [command|tool|url|web-fetch-domain] <pattern>", op)
		}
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
			return fmt.Errorf("usage: /allowlist reset [commands|tools|urls|web-fetch-domains|all]")
		}
	default:
		return fmt.Errorf("usage: /allowlist [view [effective|workspace|global]|[workspace|global] add|remove|reset ...]")
	}
	removed, err := profile.EditAllowlistWithCount(t.Storage, t.launchDirectory(), t.Repo, scope, op, rule, group)
	if err != nil {
		return err
	}
	message := allowlistChange(scope, op, group, rule, removed)
	if op != "remove" || removed > 0 {
		_, shadowed, err := profile.AllowlistView(t.Storage, t.launchDirectory(), t.Repo, scope)
		if err != nil {
			message += "; saved but effective source unknown and runtime reload failed (" + gateway.SafeLine(err.Error()) + ")"
		} else if shadowed {
			message += "; global rules shadowed by workspace settings"
		}
	}
	t.print("* allowlist: " + message + "\n")
	return nil
}

func allowlistChange(scope, op, group string, rule profile.Rule, removed int) string {
	if op == "reset" {
		if group != "all" {
			group += "s"
		}
		noun := "rules"
		if removed == 1 {
			noun = "rule"
		}
		return fmt.Sprintf("reset %s: removed %d %s (scope=%s)", group, removed, noun, scope)
	}
	verb := "added"
	if op == "remove" {
		verb = "removed"
		if removed == 0 {
			verb = "no matching rule for"
		}
	}
	kind := "tool " + gateway.SafeLine(rule.Permission)
	switch rule.Permission {
	case "bash":
		kind = "command"
	case "url":
		kind = "url"
	case "web_fetch":
		kind = "web-fetch-domain"
	default:
		if strings.HasPrefix(rule.Permission, "mcp_") {
			kind = "mcp " + rule.Action + " " + gateway.SafeLine(rule.Permission)
		}
	}
	return fmt.Sprintf(`%s %s: "%s" (scope=%s)`, verb, kind, gateway.SafeLine(rule.Pattern), scope)
}

func (t *Terminal) registeredTool(name string) bool {
	if t.Agent == nil {
		return false
	}
	contains := func(tools []model.Tool) bool {
		for _, tool := range tools {
			if tool.Name == name {
				return true
			}
		}
		return false
	}
	if host := t.Agent.HostTools; host != nil {
		return contains(host.Tools)
	}
	w := t.Agent.Workspace
	if w == nil {
		return false
	}
	// These tools are installed on the per-turn workspace copy. Checking
	// their names at the prompt must not trigger a provider catalog lookup.
	if name == "subagent" || name == "vision" {
		return w.AllowsAgentTool(name)
	}
	if strings.HasPrefix(name, "mcp_") {
		runtime := t.Agent.MCP
		if runtime == nil {
			runtime = w.MCP
		}
		return runtime != nil && runtime.KnownTool(name) && w.AllowsAgentTool(name)
	}
	direct, behind := w.ToolCatalog()
	return contains(direct) || contains(behind)
}

func (t *Terminal) parseAllowlistRule(kind, pattern string) (profile.Rule, error) {
	if !strings.EqualFold(kind, "mcp") {
		return permissions.AllowRuleWithRegistry(kind, pattern, t.registeredTool)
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
