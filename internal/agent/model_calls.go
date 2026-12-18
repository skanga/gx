package agent

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"time"

	"gx/internal/model"
	"gx/internal/provider"
)

type requestAttempt struct {
	suffix          []model.Message // Recovery messages saved since the request history was built.
	number          int
	automatic       bool
	summaryFallback bool
	prefixProvider  prefixCompactor
	prefixAnchor    string
}

type turnProgress struct {
	capture         *turnCapture
	providerFailure error
	priorMS         int64
	start           time.Time
	compaction      time.Duration
	input, output   uint64
}

func (p *turnProgress) summaryAt(now time.Time) *model.TurnSummary {
	return &model.TurnSummary{
		CompletedMS: now.UnixMilli(),
		DurationMS:  p.priorMS + max(0, (now.Sub(p.start)-p.compaction).Milliseconds()),
		Input:       p.input,
		Output:      p.output,
	}
}

func (p *turnProgress) settle(reply model.Message, streamed model.TokenEstimator, streamedReasoning, streamedArguments uint64) {
	n := streamed.Count()
	if reply.Usage != nil && reply.Usage.Output != nil {
		n = uint64(max(0, *reply.Usage.Output))
	} else {
		n = max(n, model.TextTokens(reply.Content))
		var arguments, reasoning uint64
		for _, call := range reply.Calls {
			arguments += model.TextTokens(call.Arguments)
		}
		if reply.Anthropic != nil {
			for _, b := range reply.Anthropic.Blocks {
				if !b.Redacted {
					reasoning += model.TextTokens(b.Text)
				}
			}
		}
		if reply.Codex != nil {
			reasoning += reply.Codex.ReasoningSummaryTokens()
		}
		if reply.Chat != nil {
			var parts struct {
				Reasoning        string
				ReasoningContent string `json:"reasoning_content"`
			}
			if json.Unmarshal([]byte(reply.Chat.Parts), &parts) == nil {
				reasoning += max(model.TextTokens(parts.Reasoning), model.TextTokens(parts.ReasoningContent))
			}
		}
		n += max(arguments, streamedArguments) + max(reasoning, streamedReasoning)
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
	var summaryModel string
	summary, hasSummaryModels := a.Provider.(summaryModelProvider)
	if purpose == "compaction" && hasSummaryModels {
		primary, fallback := summary.SummaryModels()
		summaryModel = primary
		if attempt.summaryFallback {
			summaryModel, name = fallback, fallback
		}
	}
	observeRequest := purpose == "turn" && a.Profile != ""
	if observeRequest {
		count := len(history)
		// gx carries the system instructions as the first history message.
		if count > 0 && history[0].Role == "system" {
			count--
		}
		a.observeHook(ctx, "PreModelRequest", map[string]any{"model": name, "message_count": count})
		if err := ctx.Err(); err != nil {
			return model.Message{}, err
		}
	}
	if purpose == "turn" && a.ReasoningSummary != nil {
		ctx = model.WithReasoningSummary(ctx, a.ReasoningSummary)
	}
	if purpose == "turn" && a.ToolPreview != nil {
		ctx = model.WithToolPreview(ctx, a.ToolPreview)
	}
	if purpose == "turn" && a.ToolEvent != nil {
		ctx = model.WithHostedToolEvent(ctx, func(call model.Call, status, result string) {
			if a.HostTools == nil {
				result = ""
			}
			a.ToolEvent(call, "Searching web", status, result, nil)
		})
	}
	start := time.Now()
	r := model.CallRecord{Purpose: purpose, Provider: provider, Model: name}
	var streamed model.TokenEstimator
	var reasoning, arguments uint64
	report := func() {
		if a.TokenProgress != nil && progress != nil {
			phase := "Thinking"
			if streamed.Count()+arguments > 0 {
				phase = "Generating"
			}
			a.TokenProgress(phase, progress.input, progress.output+streamed.Count()+reasoning+arguments)
		}
	}
	if progress != nil {
		report()
		ctx = model.WithStreamProgress(ctx, func(r, args uint64) { reasoning, arguments = r, args; report() })
	}
	show := func(text string) {
		if progress != nil {
			before := streamed.Count()
			streamed.Add(text)
			if streamed.Count() != before {
				report()
			}
		}
		if emit != nil {
			if text != "" && purpose != "compaction" {
				r.ShowedText = true
			}
			emit(text)
		}
	}
	var observedID uint64
	if observer := a.Observer; observer != nil {
		choice := "auto"
		if model.ToolCallsDisabled(ctx) || model.ToolRecoveryFrom(ctx) == model.ReconcileProviderTool {
			choice = "none"
		} else if model.VisionRequired(ctx) {
			choice = "required"
		}
		ctx, observedID = beginObservedModel(ctx, observer, ObservedModelRequest{Model: name, Purpose: purpose, ToolChoice: choice, History: history, Tools: tools})
	}
	var reply model.Message
	var err error
	if p, ok := a.Provider.(rebuiltTurnProvider); rebuilt && ok {
		reply, err = p.TurnAfterCompaction(ctx, history, tools, show)
	} else if attempt.prefixProvider != nil {
		reply, err = attempt.prefixProvider.CompactPrefix(ctx, history, tools, attempt.prefixAnchor)
	} else if summaryModel != "" {
		reply, err = summary.SummaryTurn(ctx, summaryModel, history, show)
	} else {
		reply, err = a.Provider.Turn(ctx, history, tools, show)
	}
	settled := time.Now()
	if progress != nil {
		progress.settle(reply, streamed, reasoning, arguments)
		if a.TokenProgress != nil {
			a.TokenProgress("Running", progress.input, progress.output)
		}
	}
	r.ElapsedMS, r.AtMS = settled.Sub(start).Milliseconds(), settled.UnixMilli()
	r.GenerationID, r.ServedModel, r.Estimate = reply.GenerationID, reply.ServedModel, reply.RequestEstimate
	if reply.Usage != nil {
		if a.ReportModelUsage != nil {
			a.ReportModelUsage(reply.Usage)
		}
		r.Input, r.Output = reply.Usage.Input, reply.Usage.Output
	}
	if attempt.automatic {
		r.ResentAs = attempt.number
	}
	setModelOutcome(&r, ctx, reply, err)
	if r.Outcome == "completed" && attempt.number > 1 {
		r.RecoveredOn = attempt.number
	}
	if a.Observer != nil {
		a.Observer.EndModel(observedID, r, reply)
	}
	if observeRequest && ctx.Err() == nil {
		var input, output *int64
		if r.Outcome == "completed" {
			input, output = r.Input, r.Output
		}
		a.observeHook(ctx, "PostModelRequest", map[string]any{"model": name, "outcome": r.Outcome, "input_tokens": input, "output_tokens": output})
	}
	if progress != nil {
		progress.providerFailure = err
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
	if purpose == "turn" && err != nil && a.DiscardUnansweredPrompt && ctx.Err() == nil && !errors.Is(err, model.ErrOutputLimit) {
		err = &ProviderTurnError{Err: err}
	}
	if purpose == "compaction" && err != nil {
		err = SummaryError{err}
	}
	return reply, err
}

func beginObservedModel(ctx context.Context, observer TurnObserver, request ObservedModelRequest) (context.Context, uint64) {
	id := observer.BeginModel(request)
	return model.WithModelEvents(ctx, model.ModelEvents{
		Admitted:      func() { observer.ModelAdmitted(id) },
		OutputStarted: func() { observer.ModelOutputStarted(id) },
	}), id
}

func observeVisionRequest(observer TurnObserver, parentID string) model.VisionRequestObserver {
	return func(ctx context.Context, name string, history []model.Message) (context.Context, func(model.Message, error)) {
		ctx, id := beginObservedModel(ctx, observer, ObservedModelRequest{Model: name, Purpose: "vision", ParentCallID: parentID, ToolChoice: "none", History: history})
		return ctx, func(reply model.Message, err error) {
			var record model.CallRecord
			setModelOutcome(&record, ctx, reply, err)
			observer.EndModel(id, record, reply)
		}
	}
}

func setModelOutcome(r *model.CallRecord, ctx context.Context, reply model.Message, err error) {
	switch {
	case ctx.Err() != nil || errors.Is(err, context.Canceled):
		r.Outcome = "cancelled"
	case err == nil || errors.Is(err, model.ErrOutputLimit):
		r.Outcome = "completed"
		switch {
		case reply.OutputCut != nil || errors.Is(err, model.ErrOutputLimit):
			r.Finish = "length"
		case reply.OtherFinish != nil:
			r.Finish = "other"
		case len(reply.Calls) > 0:
			r.Finish = "tool_calls"
		default:
			r.Finish = "stop"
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
}

// ProviderTurnError distinguishes a failed editor model request from a failed
// session write. Kept means there was already a durable reply or tool step.
type ProviderTurnError struct {
	Err  error
	Kept bool
}

func (e *ProviderTurnError) Error() string { return e.Err.Error() }
func (e *ProviderTurnError) Unwrap() error { return e.Err }

// Classify the final result after session cleanup, once per prompt regardless
// of how many tool steps or request retries it took.
func promptTraceOutcome(err error) string {
	var stream *provider.GatewayStreamFailure
	var retry *model.RetryFailure
	var review provider.ToolReviewRequired
	var httpFailure interface{ HTTPStatus() int }
	switch {
	case err == nil:
		return "assistant"
	case errors.Is(err, ErrTurnYielded):
		return "yielded"
	case errors.Is(err, model.ErrOutputLimit):
		return "provider_length"
	case errors.Is(err, ErrUserInterrupt), errors.Is(err, ErrEditorPromptCancelled), errors.Is(err, ErrCompactionCancelled):
		return "interrupted"
	case errors.Is(err, context.Canceled):
		return "cancelled"
	case errors.As(err, &review):
		return "uncertain_tool_review"
	case errors.As(err, &retry) && retry.Cause == "content_filter":
		return "content_filter"
	case errors.As(err, &httpFailure):
		return "http_error"
	case errors.As(err, &stream) && !stream.ErrorFinish:
		return "stream_interrupted"
	default:
		return "provider_error"
	}
}
