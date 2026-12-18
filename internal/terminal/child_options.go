package terminal

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"gx/internal/agent"
	"gx/internal/model"
	"gx/internal/profile"
	"gx/internal/provider"
	"gx/internal/session"
)

// Read and commit through the scheduler, leaving the worker free during
// catalog loading and ConfigChange hooks.
func (t *Terminal) childTurnOptions(ctx context.Context, row session.LiveAgent, command, query string, access func(func(*agent.Agent) error) error) (string, error) {
	var target *agent.Agent
	var original profile.AgentProfile
	var client *provider.Client
	err := access(func(child *agent.Agent) error {
		target = child
		original = child.Session.AgentProfile()
		c, _ := t.Agent.ChildProvider(child.Provider, original)
		var ok bool
		client, ok = c.(*provider.Client)
		if !ok {
			return errors.New("model settings unavailable")
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	current := client.TurnSelection(ctx)
	cycle := command == "Ctrl-T"
	if cycle {
		command = "/effort"
	}
	var caps provider.Capabilities
	if command == "/effort" || !strings.EqualFold(query, "off") {
		catalog, err := client.PickerModels(ctx)
		if err != nil {
			return "", err
		}
		if command == "/effort" {
			caps.Efforts = modelEffortLevels(client, current.Model, catalog)
		} else {
			for _, entry := range catalog {
				if entry.ID == current.Model && entry.Capabilities != nil {
					caps = *entry.Capabilities
					break
				}
			}
		}
	}
	picked, notice, err := childOptionChoice(current, command, query, caps)
	if err != nil {
		return "", err
	}
	q := question{ctx: ctx, childID: row.ID, showOnParent: true, response: make(chan string, 1)}
	if command == "/effort" && query == "" {
		if len(caps.Efforts) < 2 {
			return "", fmt.Errorf("Model %s has no reasoning effort levels to choose from.", current.Model)
		}
		menu := newEffortPicker(current.Model, caps.Efforts, current.Effort)
		choose := func(level string) {
			picked.Effort = level
			notice = "Reasoning effort: " + level
		}
		if cycle {
			choose(caps.Efforts[menu.nextEffortIndex()])
		} else {
			q.text = "Choose reasoning effort for " + row.Name + "."
			q.modelPicker = menu
			q.advanceModel = func(p *sessionPicker) *sessionPicker {
				choose(p.items[p.selected].id)
				return nil
			}
		}
	} else if picked == current {
		return notice, nil
	}
	q.submitModel = func(reply chan string) { t.checkChildModel(ctx, target, current, picked, reply) }
	answer, err := t.awaitQuestion(q)
	if err != nil || answer == "" {
		return "", err
	}
	err = access(func(child *agent.Agent) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		p := child.Session.AgentProfile()
		if p.Model != original.Model || p.Effort != original.Effort || p.Speed != original.Speed {
			return errors.New("The child's model settings changed. Try again.")
		}
		p.Effort, p.Speed = picked.Effort, picked.Speed()
		return child.Session.SetAgentProfile(p)
	})
	return notice, err
}

func childOptionChoice(current model.TurnSelection, command, query string, caps provider.Capabilities) (model.TurnSelection, string, error) {
	picked := current
	arg := strings.ToLower(query)
	switch command {
	case "/effort":
		if query != "" {
			level, err := model.ParseEffort(query)
			if err != nil || level != "auto" && !slices.Contains(caps.Efforts, level) {
				return current, "", fmt.Errorf("Invalid reasoning effort for %s.", current.Model)
			}
			picked.Effort = level
		}
		return picked, "Reasoning effort: " + picked.Effort, nil
	case "/fast":
		if arg != "" && arg != "on" && arg != "off" {
			return current, "", errors.New("usage: /fast [on|off]")
		}
		picked.Fast = arg == "on" || arg == "" && !current.Fast
		if picked.Fast && !caps.Fast {
			return current, "", errors.New("This model does not offer fast mode.")
		}
		if picked.Fast {
			picked.Ultrafast = false
		}
		return picked, "fast: " + onOff(picked.Fast), nil
	case "/ultrafast":
		switch arg {
		case "on":
			if !caps.Ultrafast {
				return current, "", errors.New("This model does not come with an Ultrafast mode.")
			}
			picked.Ultrafast, picked.Fast = true, false
		case "off":
			picked.Ultrafast = false
		case "", "status":
		default:
			return current, "", errors.New("usage: /ultrafast [on|off|status]")
		}
		return picked, "ultrafast: " + onOff(picked.Ultrafast), nil
	}
	return current, "", errors.New("unknown model setting")
}
