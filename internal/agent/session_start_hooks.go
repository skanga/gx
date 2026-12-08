package agent

import (
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"gx/internal/gateway"
	"gx/internal/profile"
)

type startedSession struct {
	note, mode, surface, profile, cwd string
}

// sessionStart keeps the start hook's system message outside the transcript so
// a reopened session can obtain fresh context from a resume hook.
func (a *Agent) sessionStart(ctx context.Context) string {
	id := a.Session.ID()
	if a.Profile == "" {
		return ""
	}
	a.sessionStartMu.Lock()
	defer a.sessionStartMu.Unlock()

	enabled, err := a.HookActivation.Enabled(a.Profile, a.Workspace.LaunchDirectory)
	if err != nil || !enabled {
		return ""
	}
	inventory, err := a.HookActivation.Load(a.Profile, a.Workspace.LaunchDirectory)
	if err != nil {
		return ""
	}
	a.noticeHeldHooks(id, inventory)
	if id == "" {
		return ""
	}
	if entry, ok := a.sessionStarts[id]; ok {
		return entry.note
	}
	event := "SessionStart"
	match := ""
	var fields map[string]any
	if a.HookSurface == "subagent" {
		event = "SubagentStart"
	} else {
		match = "startup"
		if len(a.Session.Messages()) > 0 {
			match = "resume"
		}
		fields = map[string]any{"source": match}
	}
	outcome, _ := a.dispatchHook(ctx, event, match, false, fields)
	if ctx.Err() != nil {
		return ""
	}
	note := ""
	if outcome.Context != nil {
		body := []rune(*outcome.Context)
		// fx reserves 128 of the 10,000 character budget for framing.
		body = body[:min(len(body), 10000-128)]
		note = fmt.Sprintf("<hook-context event=%q>\n%s\n</hook-context>", event, string(body))
	}
	if a.sessionStarts == nil {
		a.sessionStarts = make(map[string]startedSession)
	}
	a.sessionStarts[id] = startedSession{note: note, mode: a.PermissionMode(), surface: a.HookSurface, profile: a.Profile, cwd: a.Workspace.LaunchDirectory}
	return note
}

func (a *Agent) noticeHeldHooks(id string, list profile.HookInventory) {
	if a.HookSurface != "ask" && a.HookSurface != "acp" && a.HookSurface != "interactive" {
		return
	}
	var waiting, changed []string
	var count int
	for _, h := range list.Hooks {
		if list.Refused {
			break
		}
		var files *[]string
		switch h.Status {
		case "waiting":
			count++
			files = &waiting
		case "changed":
			files = &changed
		default:
			continue
		}
		name := h.File
		if rel, err := filepath.Rel(list.Workspace, name); err == nil && filepath.IsLocal(rel) {
			name = rel
		}
		name = gateway.SafeLine(name)
		if !slices.Contains(*files, name) {
			*files = append(*files, name)
		}
	}
	var notices [2]string
	hint := ": run gx hook trust in " + gateway.SafeLine(list.Workspace) + "."
	if a.HookSurface == "interactive" {
		hint = ". Run /trust."
	}
	if count > 0 {
		noun, action := "hooks", "They don't"
		if count == 1 {
			noun, action = "hook", "It doesn't"
		}
		notices[0] = fmt.Sprintf("This folder has %d %s (%s). %s run until you trust this folder%s", count, noun, strings.Join(waiting, ", "), action, hint)
	}
	if len(changed) > 0 {
		if a.HookSurface == "interactive" {
			hint = ". Run /trust to review them."
		}
		notices[1] = "Hooks in " + strings.Join(changed, ", ") + " changed since you trusted this folder" + hint
	}
	if notices == a.heldHookNotices[id] {
		return
	}
	if notices == [2]string{} {
		delete(a.heldHookNotices, id)
		return
	}
	if a.heldHookNotices == nil {
		a.heldHookNotices = make(map[string][2]string)
	}
	a.heldHookNotices[id] = notices
	if notices[0] != "" {
		a.notifyHook("info", notices[0])
	}
	if notices[1] != "" {
		a.notifyHook("warning", notices[1])
	}
}
