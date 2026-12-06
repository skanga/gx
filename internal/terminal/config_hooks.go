package terminal

import (
	"context"
	"errors"
	"slices"

	"gx/internal/gateway"
	"gx/internal/hooks"
	"gx/internal/profile"
)

type settingAnswer struct {
	refusal string
	notices []hooks.Notice
}

type settingCheck struct {
	ctx    context.Context
	cancel context.CancelFunc
	answer chan settingAnswer
	label  string
	apply  func() error
}

func (c *settingCheck) status() string {
	if c.answer == nil {
		return ""
	}
	label := c.label
	if label == "setting" {
		label = "setting change"
	}
	return "Checking hooks for the " + label + "… Esc twice stops it"
}

// Only the input loop applies a pending change. On session switch or exit it
// stops the hook and discards its answer before releasing the session.
func (c *settingCheck) stop() {
	if c.answer != nil {
		c.cancel()
		<-c.answer
		*c = settingCheck{}
	}
}

func (t *Terminal) changeSetting(source, key, oldValue, newValue, label string, apply func() error) error {
	if t.settingCheck.answer != nil {
		return errors.New("A hook check is still running. Press Esc twice to stop it.")
	}
	if oldValue == newValue || t.Agent.Profile == "" {
		return apply()
	}
	enabled, err := profile.HooksEnabled(t.Agent.Profile)
	if err != nil || !enabled {
		return apply()
	}
	inventory, err := profile.LoadHooks(t.Agent.Profile, t.Agent.Workspace.LaunchDirectory)
	if err != nil {
		return err
	}
	if inventory.Refused || !slices.ContainsFunc(inventory.Hooks, func(h profile.Hook) bool {
		return h.Event == "ConfigChange" && h.Matches(source) && (h.Status == "trusted" || h.Status == "changed")
	}) {
		return apply()
	}
	ctx, cancel := context.WithCancel(context.Background())
	answer := make(chan settingAnswer, 1)
	t.settingCheck = settingCheck{ctx, cancel, answer, label, apply}
	if !t.raw {
		t.print(t.settingCheck.status() + "\n")
	}
	go func() {
		refusal, notices := t.Agent.ConfigChange(ctx, source, key, oldValue, newValue)
		answer <- settingAnswer{refusal, notices}
	}()
	return nil
}

func (t *Terminal) finishSetting(answer settingAnswer) {
	c := t.settingCheck
	t.settingCheck = settingCheck{}
	defer c.cancel()
	if c.ctx.Err() != nil {
		t.print("The " + c.label + " change was cancelled.\n")
		return
	}
	for _, n := range answer.notices {
		text := "Hook " + n.Text
		if n.Kind == "message" {
			text = "Hook " + n.ID + ": " + n.Text
		}
		t.print(gateway.SafeLine(text) + "\n")
	}
	if answer.refusal != "" {
		t.print(answer.refusal + "\n")
		return
	}
	if err := c.apply(); err != nil {
		t.print(err.Error() + "\n")
	}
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
			if change.save {
				text += " (saved)"
			}
			t.print(text + "\n")
		}
		return nil
	})
}
