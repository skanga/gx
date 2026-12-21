package terminal

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"
	"unicode"

	"gx/internal/workspace"
)

func (t *Terminal) skillCommand(ctx context.Context, rest string) {
	command, arg := rest, ""
	if i := strings.IndexFunc(rest, unicode.IsSpace); i >= 0 {
		command, arg = rest[:i], strings.TrimSpace(rest[i:])
	}
	w := t.Agent.Workspace
	var message string
	var err error
	switch command {
	case "path":
		message = "gx workspace skill roots: .gx/skills and skills/\ngx managed install root: " + w.ManagedSkillsDir()
	case "add", "install":
		message, err = t.installSkills(ctx, arg)
	case "create":
		var path string
		path, err = w.CreateManagedSkill(ctx, arg)
		message = "Created " + path
	case "remove":
		err = w.RemoveManagedSkill(ctx, arg)
		message = fmt.Sprintf("Removed skill %q.", arg)
	default:
		message = "usage: /skills [list|show|path|add|install|create|remove] [name|path]"
	}
	if err != nil {
		message = err.Error()
	}
	t.print(strings.TrimSuffix(message, "\n") + "\n")
}

func (t *Terminal) installSkills(ctx context.Context, arg string) (string, error) {
	if strings.HasPrefix(arg, "npx ") || strings.HasPrefix(arg, "bunx ") {
		return t.Agent.Workspace.InstallSkills(ctx, arg, "")
	}
	source, filter, _ := strings.Cut(strings.Replace(arg, " --skill=", " --skill ", 1), " --skill ")
	source = strings.TrimSpace(source)
	if len(source) >= 2 && (source[0] == '"' || source[0] == '\'') && source[len(source)-1] == source[0] {
		source = source[1 : len(source)-1]
	}
	return t.Agent.Workspace.InstallSkills(ctx, source, strings.TrimSpace(filter))
}

// Source groups are ordered as in the fx picker. Managed gx skills and
// workspace .fx skills share the native agent tab. Mods appear under All.
var skillSources = []string{"All", "gx", "Workspace", "Claude", "Codex", "Agents", "OpenCode", "Claw"}

func skillSource(s workspace.Skill) string {
	if s.ModName != "" {
		return "All"
	}
	_, source, _ := strings.Cut(s.MenuSource, " ")
	switch strings.TrimPrefix(source, ".") {
	case "fx", "gx":
		return "gx"
	case "skills/":
		return "Workspace"
	case "claude":
		return "Claude"
	case "codex":
		return "Codex"
	case "agents":
		return "Agents"
	case "opencode":
		return "OpenCode"
	case "claw":
		return "Claw"
	}
	return "All"
}

func nextSkillSource(current, step int, available func(string) bool) int {
	for i := 1; i < len(skillSources); i++ {
		next := (current + step*i + len(skillSources)) % len(skillSources)
		if next == 0 || available(skillSources[next]) {
			return next
		}
	}
	return current
}

func (p *sessionPicker) cycleSkillSource(step int) {
	next := nextSkillSource(p.skillSource, step, func(source string) bool {
		return slices.ContainsFunc(p.all, func(item pickerItem) bool { return skillSource(*item.skill) == source })
	})
	if next != p.skillSource {
		p.skillSource = next
		p.filter(p.query)
	}
}

func (t *Terminal) openSkillsPicker(focus string) *sessionPicker {
	skills, diagnostics := t.Agent.Workspace.DiscoverSkills()
	for _, message := range diagnostics {
		t.print(message + "\n")
	}
	if len(skills) == 0 && !t.raw {
		t.print("No skills found.\n")
		return nil
	}
	slices.SortStableFunc(skills, func(a, b workspace.Skill) int { return cmp.Compare(a.MenuGroup(), b.MenuGroup()) })
	p := &sessionPicker{label: "Skills", all: make([]pickerItem, 0, len(skills))}
	focused := false
	for i := range skills {
		s := &skills[i]
		p.skillLayout.add(*s)
		label := fmt.Sprintf("%s (%q)  %s", s.Name, s.Path, s.MenuDescription)
		if s.ModName != "" {
			label += "  [mod " + s.ModName + "]"
		}
		p.all = append(p.all, pickerItem{text: label, id: s.Path, skill: s})
		if !focused && strings.EqualFold(focus, s.Name) {
			p.selected = i
			focused = true
		}
	}
	if focus != "" && !focused {
		t.print(fmt.Sprintf("Skill %q not found.\n", focus))
		return nil
	}
	p.items = p.all
	t.print("Choose a skill. Tab or Shift+Tab to change source, type to filter, Enter to add it to the draft, Esc to cancel.\n")
	p.showRows(t)
	return p
}
