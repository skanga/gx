package agent

import (
	"context"

	"gx/internal/gateway"
	"gx/internal/hooks"
)

// ConfigChange checks a session setting before it is applied. A dispatch failure
// permits the change, while a hook's deny carries a user-visible refusal.
func (a *Agent) ConfigChange(ctx context.Context, source, key, oldValue, newValue string) (string, []hooks.Notice) {
	if a.Profile == "" || oldValue == newValue {
		return "", nil
	}
	outcome, err := hooks.Dispatch(ctx, a.Profile, a.Workspace.LaunchDirectory, hooks.Event{
		Name: "ConfigChange", Surface: a.HookSurface, SessionID: a.Session.ID(), Match: source,
		Fields: map[string]any{"source": source, "key": key, "old_value": oldValue, "new_value": newValue},
	}, false)
	if err != nil || outcome.Decision != "deny" {
		return "", outcome.Notices
	}
	prefix := "A hook refused this setting change: "
	for _, notice := range outcome.Notices {
		if notice.Kind == "changed" && outcome.DecidedBy != nil && notice.ID == *outcome.DecidedBy {
			prefix = "Setting change stopped: "
			break
		}
	}
	reason := "no reason given"
	if outcome.Reason != nil {
		reason = gateway.SafeLine(*outcome.Reason)
	}
	return prefix + reason, outcome.Notices
}
