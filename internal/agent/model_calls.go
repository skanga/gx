package agent

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"time"

	"gx/internal/model"
)

type requestAttempt struct {
	number    int
	automatic bool
}

type turnProgress struct {
	priorMS       int64
	start         time.Time
	compaction    time.Duration
	input, output uint64
}

func (p *turnProgress) summaryAt(now time.Time) *model.TurnSummary {
	return &model.TurnSummary{
		CompletedMS: now.UnixMilli(),
		DurationMS:  p.priorMS + max(0, (now.Sub(p.start)-p.compaction).Milliseconds()),
		Input:       p.input,
		Output:      p.output,
	}
}

func (p *turnProgress) settle(reply model.Message, streamed model.TokenEstimator) {
	n := streamed.Count()
	if reply.Usage != nil && reply.Usage.Output != nil {
		n = uint64(max(0, *reply.Usage.Output))
	} else {
		n = max(n, model.TextTokens(reply.Content))
		for _, call := range reply.Calls {
			n += model.TextTokens(call.Arguments)
		}
		if reply.Anthropic != nil {
			for _, b := range reply.Anthropic.Blocks {
				if !b.Redacted {
					n += model.TextTokens(b.Text)
				}
			}
		}
		if reply.Codex != nil {
			for _, item := range reply.Codex.Items {
				for _, part := range item.Summary {
					n += model.TextTokens(part.Text)
				}
			}
		}
		if reply.Chat != nil {
			var parts struct {
				Reasoning        string
				ReasoningContent string `json:"reasoning_content"`
			}
			if json.Unmarshal([]byte(reply.Chat.Parts), &parts) == nil {
				n += max(model.TextTokens(parts.Reasoning), model.TextTokens(parts.ReasoningContent))
			}
		}
	}
	p.output += min(n, math.MaxUint64-p.output)
}

// Measure each submission separately so a retry or a summary follow-up cannot
// overwrite the evidence of an earlier failure.
func (a *Agent) recordedTurn(ctx context.Context, purpose string, attempt requestAttempt, rebuilt bool, history []model.Message, tools []model.Tool, emit func(string), progress *turnProgress) (model.Message, error) {
	provider, name := "", ""
	if identified, ok := a.Provider.(interface{ CallIdentity() (string, string) }); ok {
		provider, name = identified.CallIdentity()
	}
	start := time.Now()
	r := model.CallRecord{Purpose: purpose, Provider: provider, Model: name}
	var streamed model.TokenEstimator
	show := func(text string) {
		if progress != nil {
			streamed.Add(text)
		}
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
	if progress != nil {
		progress.settle(reply, streamed)
	}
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
		var snapshot *model.TurnSummary
		if progress != nil {
			snapshot = progress.summaryAt(time.Now())
		}
		if saveErr := a.Session.RecordModelCall(r, snapshot); saveErr != nil {
			return model.Message{}, saveErr
		}
	}
	return reply, err
}
