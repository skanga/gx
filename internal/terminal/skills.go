package terminal

import (
	"context"
	"fmt"
	"strings"
	"unicode"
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

func (t *Terminal) openSkillsPicker(focus string) *sessionPicker {
	skills, diagnostics := t.Agent.Workspace.DiscoverSkills()
	for _, message := range diagnostics {
		t.print(message + "\n")
	}
	if len(skills) == 0 {
		t.print("No skills found.\n")
		return nil
	}
	p := &sessionPicker{label: "Skills"}
	focused := false
	for i := range skills {
		s := &skills[i]
		label := fmt.Sprintf("%s (%q)  %s", s.Name, s.Path, s.Description)
		if s.ModName != "" {
			label += "  [mod " + s.ModName + "]"
		}
		p.all = append(p.all, pickerItem{text: label, id: s.Path, search: strings.ToLower(label), skill: s})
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
	t.print("Choose a skill. Type to filter, Enter to add it to the draft, Esc to cancel.\n")
	p.showRows(t)
	return p
}
