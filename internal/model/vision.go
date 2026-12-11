package model

import (
	"context"
	"encoding/json"
)

// ImagePromptError identifies an image-routing failure across host interfaces.
type ImagePromptError string

const (
	ImageCapabilityUnavailable ImagePromptError = "ModelImageCapabilityUnavailable"
	NativeImageUnavailable     ImagePromptError = "SubscriptionNativeImageUnavailable"
)

func (e ImagePromptError) Error() string {
	if e == ImageCapabilityUnavailable {
		return "Unable to verify image support for this model, so the image was not sent. Try again later, choose another model, or remove the image."
	}
	return "this model does not accept inline images and no vision fallback is available"
}

type ImageCatalogFailure struct{ Diagnostic string }

func (e *ImageCatalogFailure) Error() string {
	return e.Diagnostic + "\n" + ImageCapabilityUnavailable.Error()
}
func (*ImageCatalogFailure) Unwrap() error { return ImageCapabilityUnavailable }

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

// VisionRequestObserver follows one submitted batch, including an independently retried batch.
type VisionRequestObserver func(context.Context, string, []Message) (context.Context, func(Message, error))
type visionObserverKey struct{}

func WithVisionRequestObserver(ctx context.Context, observe VisionRequestObserver) context.Context {
	return context.WithValue(ctx, visionObserverKey{}, observe)
}
func VisionRequestObserverFrom(ctx context.Context) VisionRequestObserver {
	observe, _ := ctx.Value(visionObserverKey{}).(VisionRequestObserver)
	return observe
}

// ToolExecutionFailure formats a model-facing rejection before a tool runs.
func ToolExecutionFailure(tool, message, suggestion string) string {
	data, _ := json.Marshal(map[string]map[string]string{"error": {
		"type": "tool_execution_failed", "tool_name": tool, "message": message, "suggestion": suggestion,
	}})
	return string(data)
}
