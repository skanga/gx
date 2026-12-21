package agent

import (
	"context"
	"errors"
	"testing"
	"time"

	"gx/internal/model"
	"gx/internal/permissions"
)

type slowReviewIdentity struct {
	turnFunc
	preparation func()
}

func (p slowReviewIdentity) CallIdentity() (string, string) {
	p.preparation()
	return "fixture", "reviewer"
}

func TestBudgetExpiresWhilePreparingReview(t *testing.T) {
	a, _ := newTestAgent(t, "auto")
	call := toolCall("pending", "shell", map[string]string{"command": "touch pending"})
	action, err := a.Workspace.Prepare(context.Background(), call)
	if err != nil {
		t.Fatal(err)
	}
	a.Provider = slowReviewIdentity{preparation: func() { time.Sleep(20 * time.Millisecond) }, turnFunc: func(context.Context, []model.Message, []model.Tool, func(string)) (model.Message, error) {
		t.Fatal("expired request reached provider")
		return model.Message{}, nil
	}}
	allow, _, err := a.reviewWithTimeout(context.Background(), action, 10*time.Millisecond)
	_, rows, _ := a.ReviewTraces()
	if allow || !errors.Is(err, permissions.ErrReviewConstructionTimeout) || len(rows) != 1 || rows[0].Reason != "construction_timed_out" || len(rows[0].Attempts) != 0 || rows[0].CallID != "pending" {
		t.Fatal(allow, err, rows)
	}
}

func TestMalformedRetrySharesPreparationDeadline(t *testing.T) {
	a, _ := newTestAgent(t, "auto")
	call := toolCall("pending", "shell", map[string]string{"command": "touch pending"})
	ctx := context.Background()
	action, err := a.Workspace.Prepare(ctx, call)
	if err != nil {
		t.Fatal(err)
	}
	var deadlines []time.Time
	a.Provider = turnFunc(func(ctx context.Context, _ []model.Message, _ []model.Tool, _ func(string)) (model.Message, error) {
		deadline, ok := ctx.Deadline()
		if !ok {
			t.Fatal("review lacks a deadline")
		}
		deadlines = append(deadlines, deadline)
		if len(deadlines) == 1 {
			return model.Message{Content: "malformed"}, nil
		}
		return model.Message{Content: `{"allow":true}`}, nil
	})
	before := time.Now()
	allow, _, err := a.reviewWithTimeout(ctx, action, time.Second)
	if !allow || err != nil || len(deadlines) != 2 || !deadlines[0].Equal(deadlines[1]) || deadlines[0].Before(before.Add(time.Second)) {
		t.Fatal(allow, err, deadlines)
	}
}

func TestLateReviewerCompletionHoldsAction(t *testing.T) {
	a, _ := newTestAgent(t, "auto")
	ctx := context.Background()
	action, err := a.Workspace.Prepare(ctx, toolCall("late", "shell", map[string]string{"command": "touch pending"}))
	if err != nil {
		t.Fatal(err)
	}
	sends := 0
	a.Provider = turnFunc(func(ctx context.Context, _ []model.Message, _ []model.Tool, _ func(string)) (model.Message, error) {
		sends++
		<-ctx.Done()
		return model.Message{Content: `{"allow":true}`}, nil
	})
	allow, _, err := a.reviewWithTimeout(ctx, action, 100*time.Millisecond)
	if allow || sends != 1 || !errors.Is(err, permissions.ErrReviewConstructionTimeout) {
		t.Fatal(allow, sends, err)
	}
}

func TestTemporaryReviewRetryGetsFreshDeadline(t *testing.T) {
	a, _ := newTestAgent(t, "auto")
	ctx := context.Background()
	action, err := a.Workspace.Prepare(ctx, toolCall("retry", "shell", map[string]string{"command": "touch pending"}))
	if err != nil {
		t.Fatal(err)
	}
	var deadlines []time.Time
	a.Provider = turnFunc(func(ctx context.Context, _ []model.Message, _ []model.Tool, _ func(string)) (model.Message, error) {
		deadline, _ := ctx.Deadline()
		deadlines = append(deadlines, deadline)
		if len(deadlines) == 1 {
			return model.Message{}, &model.RetryFailure{Cause: "server", After: time.Millisecond, Err: errors.New("temporary")}
		}
		return model.Message{Content: `{"allow":true}`}, nil
	})
	allow, _, err := a.reviewWithTimeout(ctx, action, time.Second)
	if !allow || err != nil || len(deadlines) != 2 || !deadlines[1].After(deadlines[0]) {
		t.Fatal(allow, err, deadlines)
	}
}

func TestCancelPreparingReview(t *testing.T) {
	a, _ := newTestAgent(t, "auto")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	action, err := a.Workspace.Prepare(ctx, toolCall("cancel", "shell", map[string]string{"command": "touch pending"}))
	if err != nil {
		t.Fatal(err)
	}
	a.Provider = slowReviewIdentity{preparation: cancel, turnFunc: func(context.Context, []model.Message, []model.Tool, func(string)) (model.Message, error) {
		t.Fatal("cancelled review reached provider")
		return model.Message{}, nil
	}}
	allow, _, err := a.review(ctx, action)
	_, rows, _ := a.ReviewTraces()
	if allow || !errors.Is(err, context.Canceled) || len(rows) != 1 || rows[0].Reason != "Cancelled" || len(rows[0].Attempts) != 0 {
		t.Fatal(allow, err, rows)
	}
}
