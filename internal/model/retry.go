package model

import (
	"context"
	"errors"
	"time"
)

var ErrRequestRejected = errors.New("The provider rejected this request")

var ErrOutOfCredits = errors.New("Out of credits")

// RetryFailure carries only a local diagnostic suitable for displaying in a
// retry notice. Provider bodies and URLs can contain credentials.
type RetryFailure struct {
	Notice string // Interactive guidance shown once before automatic retries.
	Fast   bool
	Cause  string
	Label  string
	After  time.Duration
	Err    error
}

func (e *RetryFailure) Error() string { return e.Err.Error() }
func (e *RetryFailure) Unwrap() error { return e.Err }

type RetryStatus struct {
	State   string `json:"state"`
	Attempt int    `json:"attempt"`
	Cause   string `json:"cause,omitempty"`
	Message string `json:"message,omitempty"`
}

type normalSpeedKey struct{}

func WithoutFast(ctx context.Context) context.Context {
	return context.WithValue(ctx, normalSpeedKey{}, true)
}
func FastDisabled(ctx context.Context) bool { off, _ := ctx.Value(normalSpeedKey{}).(bool); return off }

// ToolRecovery describes the evidence left by a failed model request.
type ToolRecovery string

const (
	ContinueConfirmedTool ToolRecovery = "confirmed"
	RegenerateLocalTool   ToolRecovery = "regenerate_local"
	RepeatProviderSearch  ToolRecovery = "repeat_search"
	ReconcileProviderTool ToolRecovery = "reconcile"
)

func (s ToolRecovery) Prompt() string {
	switch s {
	case ContinueConfirmedTool:
		return "Continue from the confirmed tool result above without repeating the tool."
	case RegenerateLocalTool:
		return "The previous response ended during an incomplete tool call. gx did not execute that call. Recreate it only if it is still needed."
	case RepeatProviderSearch:
		return "The previous response ended while a search was running at the provider, and gx did not run any other call from it. Use a search result shown above, or search again if you still need one."
	case ReconcileProviderTool:
		return "Reconcile the available tool evidence above before continuing. Do not repeat the tool unless the evidence proves it is safe."
	}
	return ""
}

type toolRecoveryKey struct{}

func WithToolRecovery(ctx context.Context, recovery ToolRecovery) context.Context {
	return context.WithValue(ctx, toolRecoveryKey{}, recovery)
}
func ToolRecoveryFrom(ctx context.Context) ToolRecovery {
	recovery, _ := ctx.Value(toolRecoveryKey{}).(ToolRecovery)
	return recovery
}

type noToolChoiceKey struct{}

func WithoutToolCalls(ctx context.Context) context.Context {
	return context.WithValue(ctx, noToolChoiceKey{}, true)
}

func ToolCallsDisabled(ctx context.Context) bool {
	v, _ := ctx.Value(noToolChoiceKey{}).(bool)
	return v
}
