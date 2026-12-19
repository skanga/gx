package terminal

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"

	"gx/internal/gateway"
	"gx/internal/jsonwire"
	"gx/internal/model"
	"gx/internal/permissions"
	"gx/internal/profile"
	"gx/internal/session"
	"gx/internal/workspace"
)

const permissionUsage = "usage: /permissions [ask|auto|full-access|reset]\n       /permissions remember <allow|deny> <tool-name> <arguments-json>\n       /permissions revoke <rule-id>"

func (t *Terminal) changeSavedRule(ctx context.Context, line string) error {
	s := t.Agent.Session
	if s.ID() == "" {
		return errors.New("saved-session permission rules require an active saved session")
	}
	_, rest := nextWord(line)
	verb, rest := nextWord(rest)
	var change session.PermissionChange
	var err error
	var title, explanation, scope string
	if strings.EqualFold(verb, "revoke") {
		id, e := strconv.ParseUint(rest, 10, 64)
		if e != nil {
			return errors.New(permissionUsage)
		}
		change, err = s.PrepareRevokeRule(id)
		title = "Revoke this saved-session permission rule?"
		explanation = fmt.Sprintf("Remove rule %d from the saved session.", id)
	} else {
		decision, args := nextWord(rest)
		decision = strings.ToLower(decision)
		tool, args := nextWord(args)
		if (decision != "allow" && decision != "deny") || tool == "" || args == "" {
			return errors.New(permissionUsage)
		}
		switch tool {
		case "monitor", "vision", "ask_user_question", "read_tool_result", "install_skill", "web_fetch", "shell", "edit_file", "write_file":
		default:
			if strings.HasPrefix(tool, "mcp_") && t.Agent.MCP != nil && t.registeredTool(tool) {
				if !jsonwire.Valid([]byte(args)) || !jsonwire.ValidWithinDepth(args, 128) || !strings.HasPrefix(strings.TrimSpace(args), "{") {
					return errors.New("expected MCP arguments as a JSON object")
				}
				break
			}
			if !permissions.IsFileQuery(tool) {
				return errors.New("could not prepare that exact permission action without executing it")
			}
		}
		call := model.Call{Name: tool, Arguments: args}
		var action *workspace.Action
		var e error
		if strings.HasPrefix(tool, "mcp_") {
			// Discovery lives on the agent. Only turn-local workspace copies have its runtime.
			w := *t.Agent.Workspace
			w.MCP = t.Agent.MCP
			rules, err := profile.EffectivePermissionRules(t.Storage, t.launchDirectory(), t.Repo)
			if err != nil {
				return err
			}
			if rules.DenyAll(tool) || rules.Decision(tool, tool) == "deny" {
				return errors.New("could not prepare that exact permission action without executing it")
			}
			action, e = w.Prepare(ctx, call)
		} else if tool == "write_file" || tool == "edit_file" {
			// Rule management preflights mutations in ask mode even when
			// the current turn has full access. Never mutate the live workspace.
			w := *t.Agent.Workspace
			w.ToolRules, e = profile.EffectivePermissionRules(t.Storage, t.launchDirectory(), t.Repo)
			if e == nil {
				action, e = w.Prepare(ctx, call)
			}
			if errors.Is(e, workspace.ErrMutationPolicyDenied) {
				return errors.New("could not prepare that exact permission action without executing it")
			}
		} else if tool == "vision" {
			action, e = t.Agent.Workspace.PrepareVisionPermission(call)
		} else if tool == "shell" {
			action, e = t.Agent.Workspace.PrepareShellPermission(ctx, call)
		} else if tool == "monitor" {
			action, e = t.Agent.Workspace.PrepareMonitorPermission(ctx, call)
		} else {
			action, e = t.Agent.Workspace.Prepare(ctx, call)
		}
		if e != nil {
			return fmt.Errorf("could not prepare exact permission action: %s", gateway.SafeLine(e.Error()))
		}
		key, grantable := permissions.ExactActionKey(action)
		if key.Kind == "" || !grantable {
			return errors.New("this action does not support saved permission rules")
		}
		var display string
		if action.IsMCPCall() || tool == "vision" || tool == "read_tool_result" || tool == "ask_user_question" {
			display = tool
			scope = "\nTarget: " + gateway.SafeLine(action.Target) + "\nArguments: " + gateway.SafeLine(args)
		} else if action.Edit != nil {
			display = action.MutationPermissionLabel()
			scope = "\nTarget: " + gateway.SafeLine(action.Target) + "\nArguments: " + gateway.SafeLine(args)
		} else if tool == "shell" && action.PermissionTool() == "terminal" {
			var label struct{ Action string }
			if err := json.Unmarshal([]byte(args), &label); err != nil {
				return err
			}
			display = strings.TrimSpace("shell " + label.Action)
			scope = "\nTarget: shell\nArguments: " + gateway.SafeLine(args)
		} else if action.Call.Name == "shell" {
			_, execution, _ := action.PermissionCommand()
			display = "shell.run " + action.ShellCommand()
			scope = "\nDirectory: " + gateway.SafeLine(action.Target) + "\nExecution: " + execution
		} else {
			target := action.Target
			if installTarget, ok := action.SkillPermissionTarget(); ok {
				target = installTarget
			} else if permissions.IsFileQuery(tool) {
				if _, e := os.Stat(target); e != nil {
					return fmt.Errorf("could not prepare exact permission action: %s", gateway.SafeLine(e.Error()))
				}
			}
			var fields map[string]json.RawMessage
			if err := json.Unmarshal([]byte(args), &fields); err != nil {
				return err
			}
			field := "pattern"
			if tool == "read_file" {
				field = "path"
			} else if tool == "monitor" {
				field = "action"
			} else if tool == "install_skill" {
				field = "source"
			} else if tool == "web_fetch" {
				field = "url"
			}
			var label string
			if err := json.Unmarshal(fields[field], &label); err != nil {
				return err
			}
			display = tool + " " + label
			scope = "\nTarget: " + gateway.SafeLine(target) + "\nArguments: " + gateway.SafeLine(args)
		}
		change, err = s.PrepareRule(key, display, decision)
		title = "Remember " + decision + " for this saved session?"
		explanation = "Confirm this exact saved-session permission rule. The action will not run."
		if change.RuleID() != 0 {
			explanation = "Confirm replacement of the existing exact saved-session rule. The action will not run."
		}
	}
	if err != nil {
		return err
	}
	menu := &approvalMenu{choices: []approvalChoice{{"Confirm", "yes"}, {"Cancel", "no"}}}
	prefix := "Allow? [y/N] "
	if t.raw {
		prefix = "Confirm? "
	}
	answer, err := t.awaitQuestion(question{
		ctx: ctx, approval: menu, prefix: prefix, response: make(chan string, 1),
		text:   title + "\n" + explanation + "\n" + gateway.SafeLine(change.Identity()) + scope,
		status: title + " [1] Confirm [2] Cancel",
	})
	if err != nil {
		return err
	}
	if !strings.EqualFold(answer, "y") && !strings.EqualFold(answer, "yes") {
		t.print("Permission change cancelled.\n")
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := change.Apply(); err != nil {
		return err
	}
	t.print("* permissions: saved-session permission rule updated\n")
	return nil
}
