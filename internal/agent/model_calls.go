package agent

import (
	"context"
	"errors"
	"time"

	"gx/internal/model"
)

type requestAttempt struct {
	number    int
	automatic bool
}

// Measure each submission separately so a retry or a summary follow-up cannot
// overwrite the evidence of an earlier failure.
func (a *Agent) recordedTurn(ctx context.Context, purpose string, attempt requestAttempt, rebuilt bool, history []model.Message, tools []model.Tool, emit func(string)) (model.Message, error) {
	provider, name := "", ""
	if identified, ok := a.Provider.(interface{ CallIdentity() (string, string) }); ok {
		provider, name = identified.CallIdentity()
	}
	start := time.Now()
	r := model.CallRecord{Purpose: purpose, Provider: provider, Model: name}
	show := func(text string) {
		if emit != nil {
			if text != "" {
				r.ShowedText = true
			}
			emit(text)
		}
	}
	var reply model.Message
	var err error
	if p, ok := a.Provider.(rebuiltTurnProvider); rebuilt && ok {
		reply, err = p.TurnAfterCompaction(ctx, history, tools, show)
	} else {
		reply, err = a.Provider.Turn(ctx, history, tools, show)
	}
	settled := time.Now()
	r.ElapsedMS, r.AtMS = settled.Sub(start).Milliseconds(), settled.UnixMilli()
	r.GenerationID, r.ServedModel, r.Estimate = reply.GenerationID, reply.ServedModel, reply.RequestEstimate
	if reply.Usage != nil {
		r.Input, r.Output = reply.Usage.Input, reply.Usage.Output
	}
	if attempt.automatic {
		r.ResentAs = attempt.number
	}
	switch {
	case ctx.Err() != nil || errors.Is(err, context.Canceled):
		r.Outcome = "cancelled"
	case err == nil || errors.Is(err, model.ErrOutputLimit):
		r.Outcome = "completed"
		switch {
		case reply.OutputCut != nil || errors.Is(err, model.ErrOutputLimit):
			r.Finish = "length"
		case len(reply.Calls) > 0:
			r.Finish = "tool_calls"
		default:
			r.Finish = "stop"
		}
		if attempt.number > 1 {
			r.RecoveredOn = attempt.number
		}
	default:
		r.Outcome, r.Failure = "failed", "provider_error"
		var retry *model.RetryFailure
		var classified interface{ FailureKind() string }
		if errors.As(err, &retry) {
			r.Failure = retry.Cause
			r.RetryAfter = int64(retry.After / time.Second)
		}
		if errors.As(err, &classified) {
			r.Failure = classified.FailureKind()
		} else if errors.Is(err, model.ErrContextOverflow) {
			r.Failure = "request_too_large"
		}
	}
	if provider != "" || name != "" {
		if saveErr := a.Session.RecordModelCall(r); saveErr != nil {
			return model.Message{}, saveErr
		}
	}
	return reply, err
}
