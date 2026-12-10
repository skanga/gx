package agent

import (
	"context"

	"gx/internal/model"
	"gx/internal/session"
)

// HostTools limits the turn to the functions registered by an embedded host.
type HostTools struct {
	Tools   []model.Tool
	Execute func(context.Context, model.Call) (session.ToolResultRecord, bool, error)
}

func (a *Agent) runHostTool(ctx context.Context, call model.Call) error {
	if a.ToolEvent != nil {
		a.ToolEvent(call, "", "started", "", nil)
	}
	if call.ArgumentError != "" {
		return a.recordSkipped(call, "error", call.ArgumentError)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := a.Session.Start(call, "Registered host tool"); err != nil {
		return err
	}
	if a.ToolExecuting != nil {
		a.ToolExecuting(call)
	}
	if a.Observer != nil {
		a.Observer.BeginTool(call)
	}
	record, failed, err := a.HostTools.Execute(ctx, call)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	status := "completed"
	if failed || err != nil {
		status = "error"
	}
	if err != nil {
		record.Text = err.Error()
	}
	if a.Observer != nil {
		a.Observer.EndTool(call, status, record.Text, nil)
	}
	if err := a.Session.FinishTool(call.ID, status, record); err != nil {
		return err
	}
	if a.Observer != nil {
		a.Observer.ToolResult(call, status, record.ModelOutput(status))
	}
	if a.ToolEvent != nil {
		a.ToolEvent(call, "", status, record.Text, nil)
	}
	return nil
}
