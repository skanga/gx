// Package permissions decides whether a prepared action may execute.
package permissions

import (
	"context"
	"errors"
	"fmt"

	"gx/internal/workspace"
)

type Reviewer func(context.Context, *workspace.Action) (bool, string, error)
type Prompt func(context.Context, *workspace.Action, string) (bool, error)

func (t *Turn) Decide(ctx context.Context, mode string, a *workspace.Action, review Reviewer, prompt Prompt) (bool, string, error) {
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
		if review == nil {
			if t.ReviewSkipped != nil {
				t.ReviewSkipped(ctx, a.Call, "reviewer_unconfigured")
			}
		} else if t.unavailable >= maxUnavailableReviews {
			if t.ReviewSkipped != nil {
				t.ReviewSkipped(ctx, a.Call, "turn_review_budget_exhausted")
			}
			reviewErr = errReviewBudget
		} else {
			clear, why, err := review(ctx, a)
			if ctx.Err() != nil {
				return false, "", ctx.Err()
			}
			var ended *workspace.ShellInputEnded
			if errors.As(err, &ended) {
				return false, "", err
			}
			if errors.Is(err, ErrIncompleteReview) {
				return false, t.hold(a, incompleteEvidence(a.Call.Name), ""), nil
			}
			if err == nil {
				if !clear {
					return false, t.hold(a, reviewHeld(a.Call.Name, why), why), nil
				}
				if why == "" {
					why = "Reviewer cleared this action"
				}
				return true, why, nil
			}
			reviewErr = err
		}
		reason = DescribeReviewFailure(reviewErr).explanation()
	default:
		return false, "", fmt.Errorf("unknown permission mode %q", mode)
	}
	if prompt == nil {
		if mode == "auto" {
			return false, t.unavailableResult(a.Call.Name, reviewErr), nil
		}
		return false, ApprovalRequired(a.Call.Name), nil
	}
	allow, err := prompt(ctx, a, reason)
	if ctx.Err() != nil {
		return false, reason, ctx.Err()
	}
	if errors.Is(err, ErrApprovalUnavailable) && mode == "auto" {
		return false, t.unavailableResult(a.Call.Name, reviewErr), nil
	}
	if err != nil {
		return false, reason, err
	}
	if allow {
		return true, reason + "; approved by user", nil
	}
	return false, t.decline(a), nil
}
