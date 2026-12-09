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

// HostedToolEvent reports provider-executed work through the current turn's UI.
type HostedToolEvent func(Call, string)
type hostedToolEventKey struct{}

func WithHostedToolEvent(ctx context.Context, report HostedToolEvent) context.Context {
	return context.WithValue(ctx, hostedToolEventKey{}, report)
}
func HostedToolEventFrom(ctx context.Context) HostedToolEvent {
	report, _ := ctx.Value(hostedToolEventKey{}).(HostedToolEvent)
	return report
}

// ProvisionalTool reports a local call that has not been admitted for execution.
// An empty name withdraws a provisional identity after the gateway resolves it.
type ProvisionalTool func(id, name string)
type provisionalToolKey struct{}

func WithProvisionalTool(ctx context.Context, f ProvisionalTool) context.Context {
	return context.WithValue(ctx, provisionalToolKey{}, f)
}
func ProvisionalToolFrom(ctx context.Context) ProvisionalTool {
	f, _ := ctx.Value(provisionalToolKey{}).(ProvisionalTool)
	return f
}

// ToolPreview receives a bounded argument prefix for display only. Return true
// once the target is visible. An empty name clears the current preview.
type ToolPreview func(name, prefix string) bool
type toolPreviewKey struct{}

func WithToolPreview(ctx context.Context, f ToolPreview) context.Context {
	return context.WithValue(ctx, toolPreviewKey{}, f)
}
func ToolPreviewFrom(ctx context.Context) ToolPreview {
	f, _ := ctx.Value(toolPreviewKey{}).(ToolPreview)
	return f
}

// ModelEvents reports when a provider submits a model call and sees its first output.
type ModelEvents struct {
	Admitted, OutputStarted func()
}
type modelEventsKey struct{}

func WithModelEvents(ctx context.Context, events ModelEvents) context.Context {
	return context.WithValue(ctx, modelEventsKey{}, events)
}
func ModelEventsFrom(ctx context.Context) ModelEvents {
	events, _ := ctx.Value(modelEventsKey{}).(ModelEvents)
	return events
}
