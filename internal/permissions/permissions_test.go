package permissions

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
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
			allow, _, err := new(Turn).Decide(context.Background(), tc.mode, a, review, prompt)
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
	allow, result, err := new(Turn).Decide(context.Background(), "auto", action, review, nil)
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
		allow, result, err := new(Turn).Decide(context.Background(), "auto", action, review, prompt)
		var envelope permissionResult
		if allow || err != nil || json.Unmarshal([]byte(result), &envelope) != nil ||
			!envelope.Error.Held || envelope.Error.Reason != "review_unavailable" || envelope.Error.ReviewCause != "arguments_decision" {
			t.Fatalf("got %v %s %v", allow, result, err)
		}
	}
}

func TestUnavailableReviewBudgetAndRecovery(t *testing.T) {
	var turn Turn
	action := &workspace.Action{Call: model.Call{Name: "shell", Arguments: "{}"}}
	attempts := 0
	review := func(context.Context, *workspace.Action) (bool, string, error) {
		attempts++
		return false, "", context.DeadlineExceeded
	}
	for i := 0; i <= maxUnavailableReviews; i++ {
		allow, result, err := turn.Decide(context.Background(), "auto", action, review, nil)
		var envelope permissionResult
		if allow || err != nil || json.Unmarshal([]byte(result), &envelope) != nil {
			t.Fatal(allow, result, err)
		}
		cause := "transport_timed_out"
		if i == maxUnavailableReviews {
			cause = "turn_review_budget_exhausted"
		}
		if envelope.Error.ReviewCause != cause || turn.Preserved("auto", action).Result != "" {
			t.Fatal(i, result)
		}
	}
	if attempts != maxUnavailableReviews {
		t.Fatal(attempts)
	}
	action.Routine = true
	if allow, _, err := turn.Decide(context.Background(), "auto", action, review, nil); !allow || err != nil || attempts != maxUnavailableReviews {
		t.Fatal(allow, err, attempts)
	}
}

func TestReviewHoldCacheBoundAndIdentity(t *testing.T) {
	var turn Turn
	action := &workspace.Action{Call: model.Call{Name: "shell", Arguments: "{}"}}
	first := turn.hold(action, "first", "")
	action.Call.ID = "retry"
	if turn.Preserved("auto", action).Result != first || turn.Preserved("ask", action).Result != "" {
		t.Fatal("incorrect scope")
	}
	action.Call.Arguments = "{ }"
	if turn.Preserved("auto", action).Result != "" {
		t.Fatal("different argument bytes matched")
	}
	for i := 1; i <= maxReviewHolds; i++ {
		action.Call.Arguments = strconv.Itoa(i)
		turn.hold(action, "next", "")
	}
	if len(turn.holds) != maxReviewHolds || turn.Preserved("auto", action).Result != "" {
		t.Fatal("cache exceeded capacity")
	}
	action.Call.Arguments = "{}"
	if turn.Preserved("auto", action).Result != first {
		t.Fatal("first decision was evicted")
	}
}

func TestSavedCommandIdentity(t *testing.T) {
	for _, mode := range []string{"foreground", "background", "tty"} {
		key := CommandKey("echo hello", "/repo", mode)
		if !key.ValidForSave() {
			t.Fatal(mode)
		}
		for i := 0; i < len(key.Canonical); i++ {
			if (ExactKey{Kind: "command", Canonical: key.Canonical[:i]}).ValidForSave() {
				t.Fatalf("accepted truncated %s at %d", mode, i)
			}
		}
		key.Canonical += "x"
		if key.ValidForSave() {
			t.Fatal("accepted trailing bytes")
		}
	}
	for _, key := range []ExactKey{
		CommandKey("", "/repo", "foreground"), CommandKey("ls", "", "foreground"), CommandKey("ls", "/repo", "other"),
		commandKeyForOS("ls", "/repo", "foreground", ""),
		encodeKey("command", "fx-permission-state-v1", "ls", "/repo", "foreground", "linux"),
	} {
		if key.ValidForSave() {
			t.Errorf("accepted %+v", key)
		}
	}
}
