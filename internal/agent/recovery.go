package agent

import (
	"encoding/json"
	"path/filepath"
	"strings"

	"gx/internal/session"
	"gx/internal/workspace"
)

// repeatOf finds the most recent unresolved operation that this action could
// repeat. Explicit approval binds one retry to its uncertain predecessor.
func (a *Agent) repeatOf(action *workspace.Action) string {
	resolved := map[string]bool{}
	ops := a.Session.Operations()
	for i := len(ops) - 1; i >= 0; i-- {
		op := ops[i]
		if op.RepeatOf != "" {
			resolved[op.RepeatOf] = true
		}
		if op.Status != "uncertain" || resolved[op.Call.ID] {
			continue
		}
		if repeatedAction(a.Workspace.Root, op, action) {
			return op.Call.ID
		}
	}
	return ""
}
func repeatedAction(root string, op session.Operation, action *workspace.Action) bool {
	var old struct{ Path, Cwd, Command string }
	if op.Call.Name == "shell" {
		run, err := workspace.ParseShellRun(op.Call.Arguments)
		if err != nil {
			return false
		}
		old.Command, old.Cwd = run.Command, run.Cwd
		if run.SessionID != "" {
			return action.Call.Name == "shell" && op.Call.Arguments == action.Call.Arguments && op.Target == action.Target
		}
	} else if json.Unmarshal([]byte(op.Call.Arguments), &old) != nil {
		return false
	}
	target := op.Target
	if target == "" {
		// Sessions written before the canonical target was recorded have a path
		// relative to their original worktree.
		target = old.Path
		if op.Call.Name == "shell" {
			target = old.Cwd
		}
		if !filepath.IsAbs(target) {
			target = filepath.Join(root, target)
		}
		if resolved, err := filepath.EvalSymlinks(target); err == nil {
			target = resolved
		}
	}
	if rel, err := filepath.Rel(target, action.Target); err != nil || rel != "." {
		return false
	}
	switch op.Call.Name {
	case "edit_file", "write_file":
		return action.Edit != nil
	case "shell":
		return action.Call.Name == "shell" && strings.TrimSpace(old.Command) == strings.TrimSpace(action.ShellCommand())
	default:
		return op.Call.Name == action.Call.Name && op.Call.Arguments == action.Call.Arguments
	}
}
