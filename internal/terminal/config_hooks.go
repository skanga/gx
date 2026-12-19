package terminal

import (
	"context"
	"errors"
	"slices"

	"gx/internal/agent"
	"gx/internal/hooks"
	"gx/internal/model"
	"gx/internal/profile"
)

type settingAnswer struct {
	refusal     string
	notices     []hooks.Notice
	contextNote string
}

type settingCheck struct {
	childReply chan string
	child      *agent.Agent
	ctx        context.Context
	cancel     context.CancelFunc
	answer     chan settingAnswer
	label      string
	apply      func() error
	report     func(string)
}

func (c *settingCheck) status() string {
	if c.answer == nil {
		return ""
	}
	label := c.label
	if label == "model switch hooks" {
		return "Running the model switch hooks… Esc twice stops them"
	}
	if label == "setting" {
		label = "setting change"
	}
	return "Checking hooks for the " + label + "… Esc twice stops it"
}

// Apply provider changes between requests. A turn can start while a hook
// runs, and its worker still reads the active model and speed.
func (c *settingCheck) ready(busy bool) <-chan settingAnswer {
	if !busy || c.childReply != nil || c.ctx == nil || c.ctx.Err() != nil || c.label == "permission mode" || c.label == "model switch hooks" {
		return c.answer
	}
	return nil
}

// Only the input loop applies a pending change. On session switch or exit it
// stops the hook and discards its answer before releasing the session.
func (c *settingCheck) stop() {
	if c.answer != nil {
		c.cancel()
		<-c.answer
		if c.childReply != nil {
			c.childReply <- ""
		}
		*c = settingCheck{}
	}
}

func (t *Terminal) changeSetting(source, key, oldValue, newValue, label string, apply func() error) error {
	return t.checkSetting(source, key, oldValue, newValue, label, oldValue != newValue, apply)
}

func (t *Terminal) checkSetting(source, key, oldValue, newValue, label string, changed bool, apply func() error) error {
	return t.checkChange("ConfigChange", source, label, changed, func(ctx context.Context) settingAnswer {
		refusal, notices := t.Agent.ConfigChange(ctx, source, key, oldValue, newValue)
		return settingAnswer{refusal: refusal, notices: notices}
	}, apply)
}

func (t *Terminal) checkModelSwitch(event, oldModel, newModel string, apply func() error) error {
	label := "model change"
	if event == "PostModelSwitch" {
		label = "model switch hooks"
	}
	return t.checkChange(event, "", label, oldModel != newModel, func(ctx context.Context) settingAnswer {
		outcome, refusal := t.Agent.ModelSwitch(ctx, event, oldModel, newModel)
		answer := settingAnswer{refusal: refusal, notices: outcome.Notices}
		if event == "PostModelSwitch" && outcome.Context != nil {
			answer.contextNote = *outcome.Context
		}
		return answer
	}, apply)
}

func (t *Terminal) checkChange(event, match, label string, changed bool, run func(context.Context) settingAnswer, apply func() error) error {
	if t.settingCheck.answer != nil {
		return errors.New("A hook check is still running. Press Esc twice to stop it.")
	}
	if !changed || t.Agent.Profile == "" {
		return apply()
	}
	enabled, err := t.Agent.HookActivation.Enabled(t.Agent.Profile, t.Agent.Workspace.LaunchDirectory)
	if err != nil || !enabled {
		return apply()
	}
	inventory, err := t.Agent.HookActivation.Load(t.Agent.Profile, t.Agent.Workspace.LaunchDirectory)
	if err != nil {
		return err
	}
	if !hasChangeHook(inventory, event, match) {
		return apply()
	}
	t.startSettingCheck(context.Background(), label, nil, run, apply)
	return nil
}

func hasChangeHook(inventory profile.HookInventory, event, match string) bool {
	return !inventory.Refused && slices.ContainsFunc(inventory.Hooks, func(h profile.Hook) bool {
		return h.Event == event && h.Matches(match) && (h.Status == "trusted" || h.Status == "changed")
	})
}

func (t *Terminal) startSettingCheck(parent context.Context, label string, reply chan string, run func(context.Context) settingAnswer, apply func() error) {
	ctx, cancel := context.WithCancel(parent)
	answer := make(chan settingAnswer, 1)
	t.settingCheck = settingCheck{ctx: ctx, cancel: cancel, answer: answer, label: label, apply: apply, childReply: reply}
	if !t.raw {
		t.print(t.settingCheck.status() + "\n")
	}
	go func() {
		answer <- run(ctx)
	}()
}

func (t *Terminal) finishSetting(answer settingAnswer) (dropped string) {
	c := t.settingCheck
	t.settingCheck = settingCheck{}
	defer c.cancel()
	result := ""
	if c.childReply != nil {
		defer func() { c.childReply <- result }()
	}
	report := t.print
	if c.report != nil {
		report = c.report
	}
	if c.child != nil && !c.child.ModelSwitchTargetOpen() {
		if c.childReply != nil {
			dropped = "The model change was dropped: its agent closed while its hooks ran."
			report(dropped + "\n")
		}
		return
	}
	if c.ctx.Err() != nil {
		label := c.label
		if label == "model switch hooks" {
			report("The model switch hooks were stopped.\n")
			return
		}
		if label != "model change" {
			label += " change"
		}
		report("The " + label + " was cancelled.\n")
		return
	}
	for _, n := range answer.notices {
		report(n.DisplayLine() + "\n")
	}
	if answer.refusal != "" {
		report(answer.refusal + "\n")
		return
	}
	if c.childReply != nil {
		result = "selected"
		return
	}
	if c.child != nil {
		c.child.QueueModelSwitchContext(answer.contextNote)
		return
	}
	t.Agent.QueueModelSwitchContext(answer.contextNote)
	if err := c.apply(); err != nil {
		report(err.Error() + "\n")
	}
	return
}

func (t *Terminal) observeChildSwitch(child *agent.Agent, oldModel, newModel string) {
	if !child.ModelSwitchTargetOpen() {
		return
	}
	enabled, err := child.HookActivation.Enabled(child.Profile, child.Workspace.LaunchDirectory)
	if !enabled || err != nil {
		return
	}
	inventory, err := child.HookActivation.Load(child.Profile, child.Workspace.LaunchDirectory)
	if err != nil {
		t.print(err.Error() + "\n")
		return
	}
	if !hasChangeHook(inventory, "PostModelSwitch", "") {
		return
	}
	t.startSettingCheck(context.Background(), "model switch hooks", nil, func(ctx context.Context) settingAnswer {
		outcome, _ := child.ModelSwitch(ctx, "PostModelSwitch", oldModel, newModel)
		answer := settingAnswer{notices: outcome.Notices}
		if outcome.Context != nil {
			answer.contextNote = *outcome.Context
		}
		return answer
	}, nil)
	t.settingCheck.child = child
}

// The child worker owns the resend. Keep its picker reply pending while the
// terminal checks the complete choice, so a refusal cannot partly apply it.
func (t *Terminal) checkChildModel(parent context.Context, child *agent.Agent, current, picked model.TurnSelection, reply chan string) {
	if t.settingCheck.answer != nil {
		t.print("A hook check is still running.\n")
		reply <- ""
		return
	}
	enabled, err := child.HookActivation.Enabled(child.Profile, child.Workspace.LaunchDirectory)
	if !enabled || err != nil {
		reply <- "selected"
		return
	}
	inventory, err := child.HookActivation.Load(child.Profile, child.Workspace.LaunchDirectory)
	if err != nil {
		t.print(err.Error() + "\n")
		reply <- ""
		return
	}
	effort := picked.Effort != "" && picked.Effort != current.Effort && hasChangeHook(inventory, "ConfigChange", "effort")
	speedKey, speedOn := speedChange(current, picked)
	speed := speedKey != "" && hasChangeHook(inventory, "ConfigChange", "settings")
	pre := picked.Model != current.Model && hasChangeHook(inventory, "PreModelSwitch", "")
	if !effort && !speed && !pre {
		reply <- "selected"
		return
	}
	t.startSettingCheck(parent, "model change", reply, func(ctx context.Context) settingAnswer {
		finish := child.CheckingModelSwitch()
		defer finish()
		var answer settingAnswer
		setting := func(source, key, oldValue, newValue string) {
			refusal, notices := child.ConfigChange(ctx, source, key, oldValue, newValue)
			answer.refusal = refusal
			answer.notices = append(answer.notices, notices...)
		}
		if effort {
			setting("effort", "effort", current.Effort, picked.Effort)
		}
		if speed && answer.refusal == "" && ctx.Err() == nil {
			setting("settings", speedKey, onOff(!speedOn), onOff(speedOn))
		}
		if pre && answer.refusal == "" && ctx.Err() == nil {
			outcome, refusal := child.ModelSwitch(ctx, "PreModelSwitch", current.Model, picked.Model)
			answer.notices = append(answer.notices, outcome.Notices...)
			answer.refusal = refusal
		}
		return answer
	}, nil)
	t.settingCheck.child = child
}

type permissionChange struct{ save, reset, announce bool }

func nextPermissionMode(current string, delta int) string {
	modes := []string{"ask", "auto", "full-access"}
	return modes[(slices.Index(modes, current)+len(modes)+delta)%len(modes)]
}

func (t *Terminal) changePermissionMode(selected string, change permissionChange) error {
	return t.changeSetting("permissions", "permission_mode", t.Agent.PermissionMode(), selected, "permission mode", func() error {
		if change.save {
			if err := profile.SavePermissionMode(t.Storage, selected); err != nil {
				return err
			}
		}
		if err := t.Agent.SetPermissionMode(selected); err != nil {
			return err
		}
		if change.reset {
			t.Agent.ClearGrants()
		}
		if change.announce {
			text := "Permission mode: " + selected
			if t.raw && change.save {
				text = "* permissions: mode set to " + selected
			} else if change.save {
				text += " (saved)"
			}
			t.print(text + "\n")
		}
		return nil
	})
}

// Apply a gated change only while the same child is still on screen.
func (t *Terminal) changeChildPermissionMode(id, current, next string, save, reset bool, selectedMode func() string, notice func(string)) error {
	err := t.checkChange("ConfigChange", "permissions", "permission mode", current != next, func(ctx context.Context) settingAnswer {
		refusal, notices := t.Agent.SessionConfigChange(ctx, id, "subagent", "permissions", "permission_mode", current, next)
		return settingAnswer{refusal: refusal, notices: notices}
	}, func() error {
		if selectedMode() == "" {
			return errors.New("Permission mode change dropped because the selected child changed.")
		}
		if reset {
			if err := t.Agent.SetPermissionMode("ask"); err != nil {
				return err
			}
			t.Agent.ClearGrants()
		} else {
			t.Agent.SetChildScreenMode(id, next)
		}
		applied := selectedMode()
		if save {
			if err := profile.SavePermissionMode(t.Storage, applied); err != nil {
				return err
			}
		}
		notice("Permission mode: " + applied)
		return nil
	})
	if err == nil && t.settingCheck.answer != nil {
		notice(t.settingCheck.status())
		t.settingCheck.report = func(message string) {
			if selectedMode() != "" {
				notice(message)
			} else {
				t.print(message)
			}
		}
	}
	return err
}
