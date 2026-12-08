package permissions

import (
	"context"
	"encoding/json"
	"errors"
	"strings"

	"gx/internal/model"
)

var ErrApprovalUnavailable = errors.New("permission requires an interactive approval")
var errReviewBudget = errors.New("this turn used all of its safety reviews")
var ErrIncompleteReview = errors.New("safety review evidence incomplete")
var ErrStoredAnswersUnread = errors.New("reviewer did not read all stored answers")
var ErrReviewContext = errors.New("permission review context is invalid")
var ErrInvalidReview = errors.New("invalid permission review")

type permissionFailure struct {
	ReviewCause string `json:"review_cause,omitempty"`
	Type        string `json:"type"`
	Tool        string `json:"tool_name"`
	Message     string `json:"message"`
	Reason      string `json:"reason"`
	Denied      bool   `json:"denied,omitempty"`
	Held        bool   `json:"held,omitempty"`
	Advice      string `json:"advice,omitempty"`
	Suggestion  string `json:"suggestion"`
}

type permissionResult struct {
	Error permissionFailure `json:"error"`
}

func denied(tool, reason, message, suggestion string) string {
	result := permissionFailure{Type: "tool_permission_denied", Tool: tool, Reason: reason, Message: message, Suggestion: suggestion, Denied: true}
	data, _ := json.Marshal(permissionResult{Error: result})
	return string(data)
}

func PolicyDenied(tool string) string {
	message := "Tool access was denied by configured policy"
	if tool == "web_search" || tool == "web_fetch" {
		message = "Network or browser access was denied by configured policy"
	}
	return denied(tool, "policy_denied", message, "The tool did not run. Do not retry unchanged; explain the configured policy blocker or use an allowed alternative.")
}

func ApprovalRequired(tool string) string {
	message := "Tool approval is required before this tool can run"
	switch tool {
	case "shell", "run_command", "terminal":
		message = "Shell command approval is required before this tool can run"
	case "web_search", "web_fetch":
		message = "Network or browser approval is required before this tool can run"
	}
	return denied(tool, "permission_required", message, "The tool did not run. Noninteractive mode cannot show an approval prompt. Rerun interactively to approve, or configure a narrow permission rule before retrying.")
}

func reviewHeld(tool, advice string) string {
	result := permissionFailure{Type: "tool_review_held", Tool: tool, Reason: "review_caution", Message: "Action held after safety review", Held: true,
		Advice: model.RedactDiagnostic(strings.TrimSpace(advice)), Suggestion: "The action did not run. Use the review advice to choose a materially different safe action, or explain why no safe path remains."}
	data, _ := json.Marshal(permissionResult{Error: result})
	return string(data)
}

func incompleteEvidence(tool string) string {
	result := permissionFailure{Type: "tool_review_held", Tool: tool, Reason: "review_evidence_incomplete", Held: true,
		Message:    "Safety review evidence incomplete; action held",
		Suggestion: "The action did not run because safety review could not inspect the complete exact action. Do not retry unchanged; reduce the action or supporting evidence to fit the review limits, or choose a materially different fully inspectable action."}
	data, _ := json.Marshal(permissionResult{Error: result})
	return string(data)
}

func reviewUnavailable(tool string, err error) string {
	result := permissionFailure{
		Type: "tool_review_held", Tool: tool, Held: true, Reason: "review_unavailable",
		Message:    "Safety reviewer unavailable; action held",
		Suggestion: "The action did not run because safety review was unavailable. Wait, then try the same action again.",
	}
	switch {
	case errors.Is(err, errReviewBudget):
		result.ReviewCause = "turn_review_budget_exhausted"
		result.Suggestion = "The action did not run because this turn used all of its safety reviews. Continue with a different safe action or explain the blocker."
	case err == nil:
		result.ReviewCause = "reviewer_unconfigured"
	case errors.Is(err, ErrStoredAnswersUnread):
		result.ReviewCause = "stored_answers_unread"
		result.Message = "Held: the review could not read the user's full answers to the earlier question."
		result.Suggestion = "The action did not run because the review could not read all of the user's answers to the earlier question. Ask again with fewer or shorter questions, or continue with a different safe action."
	case errors.Is(err, ErrReviewContext):
		result.ReviewCause = "invalid_context"
	case errors.Is(err, ErrInvalidReview):
		result.ReviewCause = "arguments_decision"
		result.Message = "Safety reviewer returned an invalid response; action held"
		result.Suggestion = "The action did not run because the reviewer did not return a valid decision. Wait, then try the same action again."
	case errors.Is(err, context.DeadlineExceeded):
		result.ReviewCause = "transport_timed_out"
	default:
		result.ReviewCause = "transport_call_failed"
	}
	data, _ := json.Marshal(permissionResult{Error: result})
	return string(data)
}

// DenialSummary preserves plain-text results from earlier sessions.
func DenialSummary(result string) string {
	var envelope permissionResult
	if json.Unmarshal([]byte(result), &envelope) != nil {
		return result
	}
	e := envelope.Error
	if e.Message == "" || (e.Type != "tool_permission_denied" && e.Type != "tool_review_held") {
		return result
	}
	if e.Advice != "" {
		return e.Message + ": " + e.Advice
	}
	return e.Message
}
