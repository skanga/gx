package mcp

import (
	"context"
	"testing"
	"time"
)

func TestRequestHardTimeoutDuringConfirmation(t *testing.T) {
	ctx, cancel := context.WithCancelCause(context.Background())
	defer cancel(nil)
	clock := &requestTimeout{idle: time.Hour, hard: 20 * time.Millisecond, cancel: cancel}
	clock.start()
	defer clock.finish()
	clock.progress()
	defer clock.pause()()
	select {
	case <-ctx.Done():
		if context.Cause(ctx) != errOperationTimeout {
			t.Fatal(context.Cause(ctx))
		}
	case <-time.After(time.Second):
		t.Fatal("confirmation suspended the hard deadline")
	}
}
