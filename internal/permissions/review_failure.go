package permissions

import (
	"context"
	"errors"
	"fmt"
)

// ReviewFailure carries the diagnostic for one pending action. Detail is a
// local transport condition or an HTTP status, never a provider response body.
type ReviewFailure struct {
	Err      error
	Reason   string
	Attempts int
	Detail   string
}

func (f *ReviewFailure) Error() string { return f.Reason }
func (f *ReviewFailure) Unwrap() error { return f.Err }

// DescribeReviewFailure also accepts failures from reviewers without attempt metadata.
func DescribeReviewFailure(err error) ReviewFailure {
	var failure *ReviewFailure
	if errors.As(err, &failure) {
		return *failure
	}
	f := ReviewFailure{Err: err, Reason: "transport_call_failed", Attempts: 1}
	switch {
	case err == nil:
		f.Reason = "reviewer_unconfigured"
	case errors.Is(err, errReviewBudget):
		f.Reason = "turn_review_budget_exhausted"
	case errors.Is(err, ErrReviewConstructionTimeout):
		f.Reason = "construction_timed_out"
	case errors.Is(err, ErrReviewContext):
		f.Reason = "invalid_context"
	case errors.Is(err, ErrInvalidReview):
		f.Reason = "arguments_decision"
	case errors.Is(err, ErrStoredAnswersUnread):
		f.Reason = "stored_answers_unread"
	case errors.Is(err, context.DeadlineExceeded):
		f.Reason, f.Detail = "transport_timed_out", "Timeout"
	}
	return f
}

func (f ReviewFailure) explanation() string {
	detail := f.Detail
	if detail == "" {
		detail = f.Reason
	}
	var message string
	if errors.Is(f.Err, ErrInvalidReview) {
		return "Safety review unavailable: the reviewer did not return a valid decision. Allow or reject this action yourself."
	}
	switch f.Reason {
	case "transport_transient", "transport_timed_out":
		message = fmt.Sprintf(": no answer after %d tries (%s).", f.Attempts, detail)
	case "transport_call_failed", "transport_permanent":
		message = fmt.Sprintf(": the reviewer refused the request (%s).", detail)
	case "reviewer_unconfigured", "transport_unconfigured":
		message = ": no reviewer is set up."
	case "turn_review_budget_exhausted":
		message = ": this turn used all of its reviews."
	case "stored_answers_unread":
		message = ": the reviewer could not read all of your earlier answers."
	default:
		message = " (" + f.Reason + ")."
	}
	return "Safety review unavailable" + message + " Allow or reject this action yourself."
}
