// Package permissions decides whether a prepared action may execute.
package permissions

import (
	"context"
	"fmt"

	"gx/internal/workspace"
)

type Reviewer func(context.Context, *workspace.Action) (bool, string, error)
type Prompt func(context.Context, *workspace.Action, string) (bool, error)

func Decide(ctx context.Context, mode string, a *workspace.Action, review Reviewer, prompt Prompt) (bool, string, error) {
	if err := ctx.Err(); err != nil {
		return false, "", err
	}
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
				if why == "" {
					if clear {
						why = "Reviewer cleared this action"
					} else {
						why = "Reviewer held this action"
					}
				}
				return clear, why, nil
			}
			reason += ": " + err.Error()
		}
	default:
		return false, "", fmt.Errorf("unknown permission mode %q", mode)
	}
	if prompt == nil {
		return false, reason, nil
	}
	allow, err := prompt(ctx, a, reason)
	if ctx.Err() != nil {
		return false, reason, ctx.Err()
	}
	if err != nil {
		return false, reason, err
	}
	if allow {
		return true, reason + "; approved by user", nil
	}
	return false, reason + "; declined by user", nil
}
