package agent

import (
	"context"
	"strings"

	"gx/internal/gateway"
	"gx/internal/hooks"
)

// ConfigChange checks a session setting before it is applied. A dispatch failure
// permits the change, while a hook's deny carries a user-visible refusal.
func (a *Agent) ConfigChange(ctx context.Context, source, key, oldValue, newValue string) (string, []hooks.Notice) {
	return a.SessionConfigChange(ctx, "", a.HookSurface, source, key, oldValue, newValue)
}

func (a *Agent) SessionConfigChange(ctx context.Context, id, surface, source, key, oldValue, newValue string) (string, []hooks.Notice) {
	if a.Profile == "" {
		return "", nil
	}
	if id == "" {
		id = a.Session.ID()
	}
	outcome, err := hooks.Dispatch(ctx, a.Profile, a.Workspace.LaunchDirectory, hooks.Event{Activation: a.HookActivation,
		Name: "ConfigChange", Surface: surface, SessionID: id, Match: source,
		Fields: map[string]any{"source": source, "key": key, "old_value": oldValue, "new_value": newValue},
	}, false)
	return changeRefusal(outcome, err, "A hook refused this setting change: ", "Setting change stopped: "), outcome.Notices
}

func (a *Agent) ModelSwitch(ctx context.Context, event, oldModel, newModel string) (hooks.Outcome, string) {
	outcome, err := hooks.Dispatch(ctx, a.Profile, a.Workspace.LaunchDirectory, hooks.Event{Activation: a.HookActivation,
		Name: event, Surface: a.HookSurface, SessionID: a.Session.ID(),
		Fields: map[string]any{"old_model": oldModel, "new_model": newModel},
	}, false)
	return outcome, changeRefusal(outcome, err, "A hook refused the model change: ", "Model change stopped: ")
}

func changeRefusal(outcome hooks.Outcome, err error, prefix, stopped string) string {
	if err != nil || outcome.Decision != "deny" {
		return ""
	}
	for _, notice := range outcome.Notices {
		if notice.Kind == "changed" && outcome.DecidedBy != nil && notice.ID == *outcome.DecidedBy {
			prefix = stopped
			break
		}
	}
	reason := "no reason given"
	if outcome.Reason != nil {
		reason = gateway.SafeLine(*outcome.Reason)
	}
	return prefix + reason
}

func (a *Agent) QueueModelSwitchContext(text string) {
	if text == "" {
		return
	}
	a.sessionStartMu.Lock()
	defer a.sessionStartMu.Unlock()
	if a.modelSwitchNotes == nil {
		a.modelSwitchNotes = make(map[string][]string)
	}
	id := a.Session.ID()
	if id == "" || len(a.modelSwitchNotes[id]) >= 64 {
		return
	}
	note := []rune("<hook-context event=\"PostModelSwitch\">\n" + text + "\n</hook-context>")
	a.modelSwitchNotes[id] = append(a.modelSwitchNotes[id], string(note[:min(len(note), 10000)]))
}

func (a *Agent) takeModelSwitchContext() string {
	a.sessionStartMu.Lock()
	defer a.sessionStartMu.Unlock()
	id := a.Session.ID()
	note := strings.Join(a.modelSwitchNotes[id], "\n\n")
	delete(a.modelSwitchNotes, id)
	return note
}
