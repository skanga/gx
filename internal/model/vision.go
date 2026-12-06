package model

import "context"

type requiredVisionKey struct{}

func RequireVision(ctx context.Context) context.Context {
	return context.WithValue(ctx, requiredVisionKey{}, true)
}
func VisionRequired(ctx context.Context) bool {
	v, _ := ctx.Value(requiredVisionKey{}).(bool)
	return v
}

const VisionOutageNotice = "None of the requested images were read by Vision. You may retry Vision, change strategy, or answer without making visual claims."

type VisionResult struct {
	FailureDetail       string
	ProviderUnavailable bool
	Content             string
	Success             bool
	Usage               *Usage
}
