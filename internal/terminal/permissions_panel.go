package terminal

import (
	"fmt"
	"path/filepath"
	"strconv"

	"gx/internal/gateway"
	"gx/internal/permissions"
	"gx/internal/profile"
)

func permissionCount(n int) string {
	if n == 0 {
		return "none"
	}
	return strconv.Itoa(n)
}

// Read settings once on open. The live grants below can change while the
// panel is temporarily hidden behind an approval.
func (t *Terminal) configuredPermissionFields() []statusField {
	rules, err := profile.EffectivePermissionRules(t.Storage, t.launchDirectory(), t.Repo)
	if err != nil {
		return []statusField{{"Configured rules", gateway.SafeLine(err.Error())}}
	}
	fields := []statusField{{"Configured rules", permissionCount(len(rules))}}
	for _, r := range rules {
		fields = append(fields, statusField{"", gateway.SafeLine(r.Action + " " + r.Permission + " → " + r.Pattern)})
	}
	return fields
}

var workspaceGrantTools = [...]string{"edit", "read", "glob", "grep"}

// gx stores a workspace approval as one grant covering four fx permissions.
func sessionGrantCount(grants []permissions.Grant) int {
	count := len(grants)
	for _, grant := range grants {
		if tool, _ := grant.TraceScope(); tool == "workspace files" {
			count += len(workspaceGrantTools) - 1
		}
	}
	return count
}

func grantFields(root string, grants []permissions.Grant) []statusField {
	fields := []statusField{{"Session grants", "none"}}
	for _, grant := range grants {
		tool, target := grant.TraceScope()
		if tool == "workspace files" {
			for _, name := range workspaceGrantTools {
				fields = append(fields, statusField{"", name + " → **"})
			}
			continue
		}
		if tool != "shell" && filepath.IsAbs(target) {
			if rel, err := filepath.Rel(root, target); err == nil {
				target = rel
			}
		}
		fields = append(fields, statusField{"", gateway.SafeLine(tool + " → " + target)})
	}
	fields[0].value = permissionCount(len(fields) - 1)
	return fields
}

func (t *Terminal) permissionFields(configured []statusField) []statusField {
	mode := t.Agent.PermissionMode()
	if mode == "full-access" {
		mode = "full access"
	}
	fields := append([]statusField{{"Mode", mode}}, configured...)
	fields = append(fields, grantFields(t.Repo, t.Agent.SessionGrants())...)
	saved := t.Agent.Session.SavedPermissionRules()
	fields = append(fields, statusField{"Saved rules", permissionCount(len(saved))})
	for _, rule := range saved {
		fields = append(fields, statusField{"", fmt.Sprintf("%d %s %s", rule.ID, rule.Decision, gateway.SafeLine(rule.Identity))})
	}
	return append(fields, statusField{"Change mode", "/permissions ask, auto, full-access, or reset"}, statusField{"Remember", "/permissions remember allow|deny <tool-name> <arguments-json>"}, statusField{"Revoke", "/permissions revoke <rule-id>"})
}
