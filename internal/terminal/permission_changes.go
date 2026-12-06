package terminal

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"gx/internal/gateway"
	"gx/internal/model"
	"gx/internal/session"
)

const permissionUsage = "usage: /permissions [ask|auto|full-access|reset]\n       /permissions remember <allow|deny> shell <arguments-json>\n       /permissions revoke <rule-id>"

func (t *Terminal) changeSavedRule(ctx context.Context, line string) error {
	s := t.Agent.Session
	if s.ID() == "" {
		return errors.New("saved-session permission rules require an active saved session")
	}
	_, rest := nextWord(line)
	verb, rest := nextWord(rest)
	var change session.PermissionChange
	var err error
	var title, scope string
	if strings.EqualFold(verb, "revoke") {
		id, e := strconv.ParseUint(rest, 10, 64)
		if e != nil {
			return errors.New(permissionUsage)
		}
		change, err = s.PrepareRevokeRule(id)
		title = fmt.Sprintf("Revoke saved-session permission rule %d", id)
	} else {
		decision, args := nextWord(rest)
		decision = strings.ToLower(decision)
		tool, args := nextWord(args)
		if (decision != "allow" && decision != "deny") || tool != "shell" || args == "" {
			return errors.New(permissionUsage)
		}
		action, e := t.Agent.Workspace.Prepare(ctx, model.Call{Name: tool, Arguments: args})
		if e != nil {
			return fmt.Errorf("could not prepare exact shell action: %s", gateway.SafeLine(e.Error()))
		}
		command, execution, grantable := action.PermissionCommand()
		if command == "" || !grantable {
			return errors.New("this action does not support saved command rules")
		}
		display := "shell.run " + action.ShellCommand()
		change, err = s.PrepareCommandRule(command, action.Target, execution, display, decision)
		title = "Remember " + decision + " for this saved session"
		if change.RuleID() != 0 {
			title = fmt.Sprintf("Replace saved-session permission rule %d with %s", change.RuleID(), decision)
		}
		scope = "\nDirectory: " + gateway.SafeLine(action.Target) + "\nExecution: " + execution
	}
	if err != nil {
		return err
	}
	answer, err := t.awaitQuestion(question{ctx: ctx, approval: newApprovalMenu(""), text: title + "\n" + gateway.SafeLine(change.Identity()) + scope, status: title, response: make(chan string, 1)})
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
	t.print("Saved-session permission rule updated.\n")
	return nil
}
