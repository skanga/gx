package agent

import (
	"context"
	"errors"

	"gx/internal/model"
	"gx/internal/session"
)

// HostTools limits the turn to the functions registered by an embedded host.
type HostTools struct {
	Tools      []model.Tool
	Concurrent map[string]bool
	Execute    func(context.Context, model.Call) (session.ToolResultRecord, bool, error)
}

// The native fx runtime executes at most sixteen adjacent non-writing
// host calls together. Each writer forms a group of its own.
func (a *Agent) runHostBatch(ctx context.Context, calls []model.Call, rerun bool) error {
	for len(calls) > 0 {
		n := 1
		if a.HostTools.Concurrent[calls[0].Name] && calls[0].ArgumentError == "" {
			for n < len(calls) && n < 16 && a.HostTools.Concurrent[calls[n].Name] && calls[n].ArgumentError == "" {
				n++
			}
		}
		if err := a.runHostGroup(ctx, calls[:n], rerun); err != nil {
			return err
		}
		calls = calls[n:]
	}
	return nil
}

type hostOutcome struct {
	record session.ToolResultRecord
	status string
}

func (a *Agent) runHostGroup(ctx context.Context, calls []model.Call, rerun bool) error {
	ctx, cancel := context.WithCancel(ctx)
	results := make([]chan hostOutcome, 0, len(calls))
	observed := 0
	endNext := func() hostOutcome {
		out := <-results[observed]
		if a.Observer != nil {
			errorName := ""
			if out.status == "cancelled" {
				errorName = "Cancelled"
			}
			a.Observer.EndTool(calls[observed], out.status, out.record.Text, errorName, out.record.Usage)
		}
		observed++
		return out
	}
	defer func() {
		cancel()
		for observed < len(results) {
			endNext()
		}
	}()
	for _, call := range calls {
		if ctx.Err() != nil {
			break
		}
		if a.ToolEvent != nil {
			a.ToolEvent(call, "", "started", "", nil)
		}
		if call.ArgumentError != "" {
			return a.recordSkipped(call, "error", call.ArgumentError)
		}
		if ctx.Err() != nil {
			break
		}
		if err := a.Session.Start(call, "Registered host tool"); err != nil {
			return err
		}
		if a.ToolExecuting != nil {
			a.ToolExecuting(call)
		}
		if a.Observer != nil {
			a.Observer.BeginTool(call, rerun)
		}
		ch := make(chan hostOutcome, 1)
		results = append(results, ch)
		go func() {
			record, failed, err := a.HostTools.Execute(ctx, call)
			status := "completed"
			switch {
			case ctx.Err() != nil && errors.Is(err, ctx.Err()):
				status = "cancelled"
			case err != nil:
				status = "error"
				record.Text = err.Error()
			case failed:
				status = "error"
			}
			ch <- hostOutcome{record, status}
		}()
	}
	// A later read may finish first. Commit receipts in model call order.
	for observed < len(results) {
		call := calls[observed]
		outcome := endNext()
		if outcome.status == "cancelled" {
			continue
		}
		if err := a.finishHostTool(call, outcome); err != nil {
			return err
		}
	}
	return ctx.Err()
}

func (a *Agent) finishHostTool(call model.Call, out hostOutcome) error {
	record := out.record
	status := out.status
	if err := a.Session.FinishTool(call.ID, status, record); err != nil {
		return err
	}
	if err := a.journalToolResult(call, status, record); err != nil {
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

func (a *Agent) journalToolResult(call model.Call, status string, record session.ToolResultRecord) error {
	if a.Journal == nil {
		return nil
	}
	data, err := a.Session.JournalToolResult(call, status, record)
	if err != nil {
		return err
	}
	return a.Journal("tool_result", data)
}
