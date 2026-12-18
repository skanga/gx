package model

import (
	"context"
	"encoding/json"
	"strings"
)

// StreamProgress reports token estimates for reasoning and tool arguments.
// This callback carries counts only.
type StreamProgress func(reasoning, arguments uint64)

type streamProgressKey struct{}

func WithStreamProgress(ctx context.Context, report StreamProgress) context.Context {
	return context.WithValue(ctx, streamProgressKey{}, report)
}

func StreamProgressFrom(ctx context.Context) StreamProgress {
	report, _ := ctx.Value(streamProgressKey{}).(StreamProgress)
	return report
}

// ReasoningSummarySink is a display-only stream of provider-supplied public summaries.
type ReasoningSummarySink func(string)
type summarySinkKey struct{}

func WithReasoningSummary(ctx context.Context, sink ReasoningSummarySink) context.Context {
	return context.WithValue(ctx, summarySinkKey{}, sink)
}

func ReasoningSummaryFrom(ctx context.Context) ReasoningSummarySink {
	sink, _ := ctx.Value(summarySinkKey{}).(ReasoningSummarySink)
	return sink
}

// HostedToolEvent reports provider-executed work through the current turn's UI.
type HostedToolEvent func(call Call, status, result string)
type hostedToolEventKey struct{}

func WithHostedToolEvent(ctx context.Context, report HostedToolEvent) context.Context {
	return context.WithValue(ctx, hostedToolEventKey{}, report)
}
func HostedToolEventFrom(ctx context.Context) HostedToolEvent {
	report, _ := ctx.Value(hostedToolEventKey{}).(HostedToolEvent)
	return report
}

// ProvisionalTool reports a local call that has not been admitted for execution.
// An empty name reserves or withdraws a hidden row. Detail is its safe display label.
type ProvisionalTool func(id, name, detail string)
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

// StreamedToolFields reads the completed display fields of an unfinished call.
func StreamedToolFields(prefix, container string) (fields, nested map[string]json.RawMessage) {
	fields, nested = map[string]json.RawMessage{}, map[string]json.RawMessage{}
	previewFields(json.NewDecoder(strings.NewReader(prefix)), fields, container, nested)
	return fields, nested
}

// Decode complete top-level scalar fields even if the next field is unfinished.
// Only the designated container can supply the nested target.
func previewFields(d *json.Decoder, target map[string]json.RawMessage, container string, nested map[string]json.RawMessage) bool {
	tok, err := d.Token()
	if text, ok := tok.(string); ok && nested == nil {
		d = json.NewDecoder(strings.NewReader(text))
		tok, err = d.Token()
	}
	if err != nil || tok != json.Delim('{') {
		return false
	}
	for d.More() {
		tok, err := d.Token()
		key, ok := tok.(string)
		if err != nil || !ok {
			return false
		}
		if key == container && nested != nil {
			if !previewFields(d, nested, "", nil) {
				return false
			}
			continue
		}
		var value json.RawMessage
		if d.Decode(&value) != nil {
			return false
		}
		switch key {
		case "agent", "open", "search", "server", "resource", "url", "query", "path", "start_line", "line_count", "pattern", "run", "include_domains", "allowed_domains":
			target[key] = value
		}
	}
	tok, err = d.Token()
	return err == nil && tok == json.Delim('}')
}
