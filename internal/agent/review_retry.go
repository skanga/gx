package agent

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strconv"
	"time"

	"gx/internal/model"
	"gx/internal/session"
)

// One budget covers all sends for the pending action, including requests for stored evidence.
type reviewRetries struct {
	backoff session.RequestRetry
	started time.Time
	budget  time.Duration
	attempt int
}

func newReviewRetries() reviewRetries {
	budget := 2 * time.Minute
	if ms, err := strconv.ParseUint(os.Getenv("GX_TEST_REVIEW_RETRY_BUDGET_MS"), 10, 32); err == nil && ms >= 100 && ms <= 120000 {
		budget = time.Duration(ms) * time.Millisecond
	}
	return reviewRetries{budget: budget}
}

// wait returns nil when another send is due, or the error that ends review.
func (r *reviewRetries) wait(ctx context.Context, err error, notice func(string)) error {
	failure := reviewTransportFailure(err)
	if failure == nil {
		return err
	}
	if r.started.IsZero() {
		r.started = time.Now()
	}
	delay, cost := retryDelay(&r.backoff, failure)
	if cost > r.budget-time.Since(r.started) {
		return err
	}
	if notice != nil {
		notice(fmt.Sprintf("Waiting for safety review · retrying (try %d)", r.attempt+1))
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
	case <-timer.C:
	}
	return ctx.Err()
}

func reviewTransportFailure(err error) *model.RetryFailure {
	var failure *model.RetryFailure
	if errors.As(err, &failure) {
		switch failure.Cause {
		case "offline", "dropped", "server", "rate_limited":
			return failure
		}
		return nil
	}
	var status interface{ HTTPStatus() int }
	if errors.Is(err, context.DeadlineExceeded) || errors.As(err, &status) && (status.HTTPStatus() == 408 || status.HTTPStatus() == 425) {
		return &model.RetryFailure{Cause: "dropped", Err: err}
	}
	return nil
}
