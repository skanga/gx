package promptcache

import (
	"context"
	"testing"
	"time"

	"gx/internal/model"
)

func TestCloseCancelsAndJoinsActivePing(t *testing.T) {
	t.Setenv("GX_TEST_CACHE_WARMING_TTL_MS", "1000")
	var w Warmer
	defer w.Close()
	started, finished := make(chan struct{}), make(chan struct{})
	gen, _ := w.Begin()
	w.Arm(context.Background(), gen, time.Now(), "claude", func(ctx context.Context, latest time.Time) (time.Time, *model.Usage, error) {
		close(started)
		<-ctx.Done()
		close(finished)
		return time.Now(), nil, ctx.Err()
	})
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("ping did not start")
	}
	w.Close()
	select {
	case <-finished:
	default:
		t.Fatal("close returned before active ping finished")
	}
}

func TestIdleCacheHitsStopAtCap(t *testing.T) {
	t.Setenv("GX_TEST_CACHE_WARMING_TTL_MS", "1000")
	var w Warmer
	defer w.Close()
	gen, _ := w.Begin()
	var pings int64
	started := time.Now()
	w.Arm(context.Background(), gen, started, "claude", func(ctx context.Context, latest time.Time) (time.Time, *model.Usage, error) {
		now := time.Now()
		pings++
		read := int64(10)
		return now, &model.Usage{CacheRead: &read}, nil
	})
	done := make(chan struct{})
	go func() { w.tasks.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(7 * time.Second):
		t.Fatal("idle cache hits continued past six TTLs")
	}
	_, usage := w.Begin()
	if pings != 6 || usage == nil || usage.CacheRead == nil || *usage.CacheRead != pings*10 {
		t.Fatalf("pings %d, usage %#v", pings, usage)
	}
	_, usage = w.Begin()
	if usage != nil {
		t.Fatal("idle usage was counted twice")
	}
}
