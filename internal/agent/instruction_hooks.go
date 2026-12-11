package agent

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"gx/internal/hooks"
	"gx/internal/profile"
)

type instructionDecision struct {
	session, path string
	policy        [32]byte
	info          os.FileInfo
	allow         bool
}

// Each session remembers at most 512 file decisions in insertion order. Ephemeral
// runs recheck each gather, as they have no session identity.
func (a *Agent) instructionFilter(ctx context.Context) func(string, os.FileInfo) (bool, error) {
	if a.Profile == "" {
		return nil
	}
	enabled, err := a.HookActivation.Enabled(a.Profile, a.Workspace.LaunchDirectory)
	if err != nil || !enabled {
		return nil
	}
	inventory, err := a.HookActivation.Load(a.Profile, a.Workspace.LaunchDirectory)
	if err != nil || inventory.Refused {
		return nil
	}
	wants := func(h profile.Hook) bool {
		return h.Event == "InstructionsLoaded" && (h.Status == "trusted" || h.Status == "changed") && (h.Matches("session_start") || h.Matches("nested_traversal"))
	}
	if !slices.ContainsFunc(inventory.Hooks, wants) {
		return nil
	}

	policy := inventory.DecisionDigest("InstructionsLoaded")
	id := a.Session.ID()
	return func(path string, info os.FileInfo) (bool, error) {
		a.instructionMu.Lock()
		defer a.instructionMu.Unlock()
		if err := ctx.Err(); err != nil {
			return false, err
		}
		index := -1
		if id != "" {
			index = slices.IndexFunc(a.instructionDecisions, func(d instructionDecision) bool { return d.session == id && d.path == path })
			if index >= 0 {
				d := a.instructionDecisions[index]
				if policy == d.policy && os.SameFile(d.info, info) && d.info.Size() == info.Size() && d.info.ModTime().Equal(info.ModTime()) {
					return d.allow, nil
				}
			}
		}
		reason := "nested_traversal"
		rel, err := filepath.Rel(filepath.Dir(path), a.Workspace.LaunchDirectory)
		if path == filepath.Join(a.Profile, "AGENTS.md") || (err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))) {
			reason = "session_start"
		}
		outcome, err := hooks.Dispatch(ctx, a.Profile, a.Workspace.LaunchDirectory, hooks.Event{Activation: a.HookActivation,
			Name: "InstructionsLoaded", Match: reason, Surface: a.HookSurface, SessionID: id,
			Fields: map[string]any{"file_path": path, "load_reason": reason},
		}, false)
		if ctx.Err() != nil {
			return false, ctx.Err()
		}
		if err != nil {
			return true, nil
		}
		allow := outcome.Decision != "deny"
		if id != "" && (outcome.Ran > 0 || !allow) && !slices.ContainsFunc(outcome.Notices, func(n hooks.Notice) bool { return n.Kind == "failure" }) {
			d := instructionDecision{id, path, policy, info, allow}
			if index >= 0 {
				a.instructionDecisions[index] = d
			} else {
				if len(a.instructionDecisions) >= 512 {
					a.instructionDecisions = slices.Delete(a.instructionDecisions, 0, 1)
				}
				a.instructionDecisions = append(a.instructionDecisions, d)
			}
		}
		return allow, nil
	}
}
