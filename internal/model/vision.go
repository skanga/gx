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

type VisionResult struct {
	Content string
	Success bool
	Usage   *Usage
}
