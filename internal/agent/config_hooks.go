package agent

import (
	"context"
	"strings"
	"time"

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

// Resume the child's working clock while a hook checks the person's choice.
// A closed or stopped child can finish before the hook returns.
func (a *Agent) CheckingModelSwitch() func() {
	wait := a.rosterTurn.Load()
	if wait == nil || (wait.state != "has a question" && wait.state != "waiting") {
		return func() {}
	}
	running := &rosterTurn{started: wait.started.Add(time.Since(wait.paused))}
	if !a.rosterTurn.CompareAndSwap(wait, running) {
		return func() {}
	}
	return func() {
		a.rosterTurn.CompareAndSwap(running, &rosterTurn{started: running.started, paused: time.Now(), state: wait.state})
	}
}

// A completed child may be idle when its post-switch hook returns.
func (a *Agent) ModelSwitchTargetOpen() bool {
	for child := a; child.parentAgent != nil; child = child.parentAgent {
		if child.parentAgent.Session.ChildID(child.agentName) != child.Session.ID() {
			return false
		}
	}
	return true
}

func (a *Agent) QueueModelSwitchContext(text string) {
	if text == "" {
		return
	}
	root := a.rootAgent()
	root.sessionStartMu.Lock()
	defer root.sessionStartMu.Unlock()
	if root.modelSwitchNotes == nil {
		root.modelSwitchNotes = make(map[string][]string)
	}
	id := a.Session.ID()
	if id == "" || len(root.modelSwitchNotes[id]) >= 64 {
		return
	}
	note := []rune("<hook-context event=\"PostModelSwitch\">\n" + text + "\n</hook-context>")
	root.modelSwitchNotes[id] = append(root.modelSwitchNotes[id], string(note[:min(len(note), 10000)]))
}

func (a *Agent) takeModelSwitchContext() string {
	root := a.rootAgent()
	root.sessionStartMu.Lock()
	defer root.sessionStartMu.Unlock()
	id := a.Session.ID()
	note := strings.Join(root.modelSwitchNotes[id], "\n\n")
	delete(root.modelSwitchNotes, id)
	return note
}
