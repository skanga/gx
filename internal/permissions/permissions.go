// Package permissions decides whether a prepared action may execute.
package permissions

import (
	"context"
	"errors"
	"fmt"

	"gx/internal/model"
	"gx/internal/workspace"
)

type Reviewer func(context.Context, *workspace.Action) (bool, string, error)
type Prompt func(context.Context, *workspace.Action, string) (bool, error)

func Decide(ctx context.Context, mode string, a *workspace.Action, review Reviewer, prompt Prompt) (bool, string, error) {
	if err := ctx.Err(); err != nil {
		return false, "", err
	}
	var reviewErr error
	reason := "Approval requested in ask mode"
	switch mode {
	case "full-access":
		return true, "Full access selected", nil
	case "ask":
	case "auto":
		if a.Routine {
			return true, "Routine action", nil
		}
		reason = "Safety review unavailable"
		if review != nil {
			clear, why, err := review(ctx, a)
			if ctx.Err() != nil {
				return false, "", ctx.Err()
			}
			if err == nil {
				if !clear {
					return false, reviewHeld(a.Call.Name, why), nil
				}
				if why == "" {
					why = "Reviewer cleared this action"
				}
				return true, why, nil
			}
			reviewErr = err
			reason += ": " + model.RedactDiagnostic(err.Error())
		}
	default:
		return false, "", fmt.Errorf("unknown permission mode %q", mode)
	}
	if prompt == nil {
		if mode == "auto" {
			return false, reviewUnavailable(a.Call.Name, reviewErr), nil
		}
		return false, ApprovalRequired(a.Call.Name), nil
	}
	allow, err := prompt(ctx, a, reason)
	if ctx.Err() != nil {
		return false, reason, ctx.Err()
	}
	if errors.Is(err, ErrApprovalUnavailable) && mode == "auto" {
		return false, reviewUnavailable(a.Call.Name, reviewErr), nil
	}
	if err != nil {
		return false, reason, err
	}
	if allow {
		return true, reason + "; approved by user", nil
	}
	return false, denied(a.Call.Name, "user_denied", "Permission denied by user", "The tool did not run. Do not retry unchanged; explain the denial or use a safer allowed alternative."), nil
}
