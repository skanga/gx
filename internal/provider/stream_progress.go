package provider

import (
	"context"
	"io"

	"gx/internal/model"
)

type toolStartKey struct{}

// WithToolStreamStart marks the point where steering must wait for tool completion.
func WithToolStreamStart(ctx context.Context, started func()) context.Context {
	return context.WithValue(ctx, toolStartKey{}, started)
}

func progressForStream(ctx context.Context, body io.Reader) streamProgress {
	start, _ := ctx.Value(toolStartKey{}).(func())
	return streamProgress{firstOutput: traceOutput(body), report: model.StreamProgressFrom(ctx), toolStart: start}
}

func (p *streamProgress) toolStarted() {
	p.noteTool()
	p.started()
}

func (p *streamProgress) noteTool() {
	if p.toolStart != nil {
		p.toolStart()
		p.toolStart = nil
	}
}

type streamProgress struct {
	firstOutput, toolStart func()
	report                 model.StreamProgress
	reasoning, arguments   model.TokenEstimator
}

func (p *streamProgress) started() {
	if p.firstOutput != nil {
		p.firstOutput()
	}
}

func (p *streamProgress) add(e *model.TokenEstimator, text string) {
	if text != "" && e == &p.reasoning {
		p.started()
	}
	if p.report == nil || text == "" {
		return
	}
	before := e.Count()
	e.Add(text)
	if e.Count() != before {
		p.report(p.reasoning.Count(), p.arguments.Count())
	}
}
