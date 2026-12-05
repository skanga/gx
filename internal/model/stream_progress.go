package model

import "context"

// StreamProgress reports token estimates for reasoning and tool arguments.
// Only numeric counts leave the provider parser. Visible text uses its
// existing streaming callback.
type StreamProgress func(reasoning, arguments uint64)

type streamProgressKey struct{}

func WithStreamProgress(ctx context.Context, report StreamProgress) context.Context {
	return context.WithValue(ctx, streamProgressKey{}, report)
}

func StreamProgressFrom(ctx context.Context) StreamProgress {
	report, _ := ctx.Value(streamProgressKey{}).(StreamProgress)
	return report
}
