package agent

import (
	"context"
	"errors"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"gx/internal/model"
	"gx/internal/session"
)

func TestCancelFullHostReadGroup(t *testing.T) {
	a, _ := newTestAgent(t, "ask")
	entered := make(chan string, 20)
	var exited atomic.Int32
	a.HostTools = &HostTools{
		Concurrent: map[string]bool{"lookup": true},
		Execute: func(ctx context.Context, c model.Call) (session.ToolResultRecord, bool, error) {
			entered <- c.ID
			<-ctx.Done()
			exited.Add(1)
			return session.ToolResultRecord{}, false, ctx.Err()
		},
	}
	var batch []model.Call
	for i := 0; i < 18; i++ {
		batch = append(batch, model.Call{ID: strconv.Itoa(i), Name: "lookup", Arguments: "{}"})
	}
	batch = append(batch, model.Call{ID: "writer", Name: "save", Arguments: "{}"})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- a.runHostBatch(ctx, batch, false) }()
	for i := 0; i < 16; i++ {
		select {
		case id := <-entered:
			n, err := strconv.Atoi(id)
			if err != nil || n >= 16 {
				t.Errorf("call %s started ahead of the first group", id)
			}
		case <-ctx.Done():
			t.Fatalf("only %d calls entered the read group", i)
		}
	}
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled batch returned %v", err)
	}
	if exited.Load() != 16 || len(entered) != 0 {
		t.Fatalf("finished %d callbacks, %d unexpected starts", exited.Load(), len(entered))
	}
}
