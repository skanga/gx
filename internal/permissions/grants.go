package permissions

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"gx/internal/workspace"
)

// Grant describes the scope shown to the user before a session approval.
type Grant struct {
	epoch                           uint64
	kind, target, command, identity string
	profile, shell                  string
}

func fileKind(tool string) string {
	switch tool {
	case "read_file":
		return "read"
	case "write_file", "edit_file":
		return "edit"
	case "list_files", "glob_files":
		return "list"
	case "search", "grep_files":
		return "search"
	}
	return ""
}

func within(root, path string) bool {
	rel, err := filepath.Rel(root, path)
	return err == nil && (rel == "." || filepath.IsLocal(rel))
}

// Offers lists the scopes covered by one session approval.
func Offers(root string, a *workspace.Action) []Grant {
	if targets := a.VisionPermissionTargets(); len(targets) > 0 {
		var offers []Grant
		for _, target := range targets {
			offers = append(offers, Grant{kind: "vision", target: target.Path})
		}
		return offers
	}
	return []Grant{Offer(root, a)}
}

func (g Grant) ExpiredShellGrant(epoch uint64) bool {
	return g.kind == "shell" && g.epoch != epoch
}

func (g Grant) AllowsVisionTarget(target string) bool {
	return g.kind == "vision" && g.target == target
}

func Offer(root string, a *workspace.Action) Grant {
	if target, ok := a.SkillPermissionTarget(); ok {
		return Grant{kind: "skill", target: target}
	}
	switch a.PermissionTool() {
	case "terminal":
		return Grant{kind: "terminal", target: a.Call.Name}
	case "shell":
		epoch, _ := a.ShellApprovalRevision()
		identity, _, _ := a.PermissionCommand()
		profile, shell := a.ShellStartup()
		return Grant{kind: "shell", target: a.Target, command: a.ShellCommand(), identity: identity, epoch: epoch, profile: profile, shell: shell}
	}
	if kind := fileKind(a.Call.Name); kind != "" {
		if within(root, a.Target) {
			return Grant{kind: "workspace files", target: root}
		}
		if dir := a.MutationGrantRoot(); dir != "" {
			return Grant{kind: kind, target: dir}
		}
		dir := a.Target
		if info, err := os.Stat(dir); err != nil || !info.IsDir() {
			dir = filepath.Dir(dir)
		}
		return Grant{kind: kind, target: dir}
	}
	return Grant{kind: a.Call.Name, target: a.Target}
}

func (g Grant) AllowsFileTarget(tool, path string) bool {
	kind := fileKind(tool)
	return kind != "" && (g.kind == "workspace files" || g.kind == kind) && within(g.target, path)
}

func (g Grant) Allows(a *workspace.Action) bool {
	switch g.kind {
	case "skill":
		target, ok := a.SkillPermissionTarget()
		return ok && target == g.target
	case "terminal":
		return a.PermissionTool() == "terminal" && a.Call.Name == g.target
	case "shell":
		epoch, reusable := a.ShellApprovalRevision()
		id, _, _ := a.PermissionCommand()
		return reusable && epoch == g.epoch && a.PermissionTool() == "shell" && a.Target == g.target && a.ShellCommand() == g.command && id == g.identity
	}
	if kind := fileKind(a.Call.Name); kind != "" {
		return g.AllowsFileTarget(a.Call.Name, a.Target)
	}
	return g.kind == a.Call.Name && g.target == a.Target
}

var ErrMutationScope = errors.New("file mutation permission scope could not be represented safely")

func (g Grant) MutationScope() (string, error) {
	if strings.ContainsAny(g.target, "*?") {
		return "", ErrMutationScope
	}
	if g.kind == "workspace files" {
		return "workspace file access", nil
	}
	return fmt.Sprintf("file changes under %q", g.target), nil
}

// TraceScope reports the approval scope shown in diagnostics. Shell grants
// identify the approved command. Other grants identify a path or tool target.
func (g Grant) TraceScope() (tool, target string) {
	if g.kind == "shell" {
		return g.kind, g.command
	}
	return g.kind, g.target
}

func (g Grant) String() string {
	switch g.kind {
	case "terminal":
		if g.target == "monitor" {
			return "list and stop monitors in this session"
		}
		return "send input to, poll, and stop shell jobs in this session"
	case "workspace files":
		return fmt.Sprintf("read, list, search and edit files under %q", g.target)
	case "shell":
		if g.profile != "" {
			return fmt.Sprintf("run %q in %q using %q with the %s profile", g.command, g.target, g.shell, g.profile)
		}
		return fmt.Sprintf("run %q in %q", g.command, g.target)
	case "read", "list", "edit", "search":
		return fmt.Sprintf("%s files under %q", g.kind, g.target)
	}
	return fmt.Sprintf("%s at %q", g.kind, g.target)
}
