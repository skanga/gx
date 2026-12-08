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
	Fast  bool
	Cause string
	Label string
	After time.Duration
	Err   error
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
