package agent

import (
	"context"
	"errors"

	"gx/internal/gateway"
	"gx/internal/hooks"
)

var ErrCompactHookBlocked = errors.New("Compaction blocked by hook.")

func (a *Agent) compactHooks(ctx context.Context, event, trigger string, removed, size int) (string, error) {
	if a.Profile == "" {
		return "", nil
	}
	fields := map[string]any{"trigger": trigger}
	if event == "PreCompact" {
		fields["custom_instructions"] = nil
	} else {
		fields["removed_turns"] = removed
		fields["summary_bytes"] = size
	}
	outcome, err := hooks.Dispatch(ctx, a.Profile, a.Workspace.LaunchDirectory, hooks.Event{Activation: a.HookActivation, Name: event, Match: trigger, Surface: a.HookSurface, SessionID: a.Session.ID(), TranscriptPath: a.Session.TranscriptPath(), Mode: a.PermissionMode(), Fields: fields}, false)
	if err != nil {
		return "", err
	}
	for _, n := range outcome.Notices {
		if n.Kind == "changed" && outcome.Decision == "deny" {
			continue
		}
		level := "warning"
		if n.Kind == "message" {
			level = "info"
		}
		a.notifyHook(level, n.Text)
	}
	if outcome.Decision == "deny" {
		reason := "blocked by a hook"
		if outcome.Reason != nil {
			reason = *outcome.Reason
		}
		a.notifyHook("warning", "A hook blocked this compaction: "+reason)
		return "", ErrCompactHookBlocked
	}
	if outcome.Context != nil {
		return *outcome.Context, nil
	}
	return "", nil
}

func (a *Agent) notifyHook(level, text string) {
	if a.HookNotice != nil {
		a.HookNotice(level, text)
	} else if a.Print != nil {
		a.Print(gateway.SafeLine(text) + "\n")
	}
}
