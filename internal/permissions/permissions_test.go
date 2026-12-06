package permissions

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"gx/internal/model"
	"gx/internal/workspace"
)

func TestGate(t *testing.T) {
	cases := []struct {
		name, mode                              string
		routine, reviewClear, reviewUnavailable bool
		wantReview, wantPrompt, wantAllow       bool
	}{
		{name: "full access bypasses review", mode: "full-access", wantAllow: true},
		{name: "ask prompts even on routine calls", mode: "ask", routine: true, wantPrompt: true, wantAllow: true},
		{name: "routine automatic action", mode: "auto", routine: true, wantAllow: true},
		{name: "clear review", mode: "auto", reviewClear: true, wantReview: true, wantAllow: true},
		{name: "flagged action held", mode: "auto", wantReview: true},
		{name: "unavailable review asks", mode: "auto", reviewUnavailable: true, wantReview: true, wantPrompt: true, wantAllow: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			a := &workspace.Action{Call: model.Call{Name: "shell", Arguments: `{"command": "command with spaces"}`}, Routine: tc.routine}
			var reviewed, prompted bool
			review := func(_ context.Context, received *workspace.Action) (bool, string, error) {
				reviewed = true
				if received != a {
					t.Fatal("review received a different action")
				}
				if tc.reviewUnavailable {
					return false, "", errors.New("unavailable")
				}
				return tc.reviewClear, "review reason", nil
			}
			prompt := func(_ context.Context, received *workspace.Action, reason string) (bool, error) {
				prompted = true
				if received != a || reason == "" {
					t.Fatal("prompt missing action or reason")
				}
				return true, nil
			}
			allow, _, err := Decide(context.Background(), tc.mode, a, review, prompt)
			if err != nil || allow != tc.wantAllow || reviewed != tc.wantReview || prompted != tc.wantPrompt {
				t.Fatalf("allow=%v reviewed=%v prompted=%v error=%v", allow, reviewed, prompted, err)
			}
		})
	}
}

func TestReviewHoldSeparatesAdviceFromPermissionDenial(t *testing.T) {
	action := &workspace.Action{Call: model.Call{Name: "shell"}}
	review := func(context.Context, *workspace.Action) (bool, string, error) {
		return false, "inspect token=sensitive first", nil
	}
	allow, result, err := Decide(context.Background(), "auto", action, review, nil)
	var envelope permissionResult
	if json.Unmarshal([]byte(result), &envelope) != nil || allow || err != nil {
		t.Fatalf("unexpected decision %v %s %v", allow, result, err)
	}
	e := envelope.Error
	if e.Type != "tool_review_held" || e.Reason != "review_caution" || !e.Held || e.Denied || e.Advice != "inspect token=[redacted] first" {
		t.Fatalf("unexpected review result %#v", e)
	}
}

func TestUnavailableReviewWithoutInteractivePrompt(t *testing.T) {
	action := &workspace.Action{Call: model.Call{Name: "shell"}}
	review := func(context.Context, *workspace.Action) (bool, string, error) {
		return false, "", ErrInvalidReview
	}
	for _, prompt := range []Prompt{nil, func(context.Context, *workspace.Action, string) (bool, error) {
		return false, ErrApprovalUnavailable
	}} {
		allow, result, err := Decide(context.Background(), "auto", action, review, prompt)
		var envelope permissionResult
		if allow || err != nil || json.Unmarshal([]byte(result), &envelope) != nil ||
			!envelope.Error.Held || envelope.Error.Reason != "review_unavailable" || envelope.Error.ReviewCause != "arguments_decision" {
			t.Fatalf("got %v %s %v", allow, result, err)
		}
	}
}
