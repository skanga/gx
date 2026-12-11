package terminal

import (
	"context"
	"slices"
	"time"

	"gx/internal/provider"
)

type pickerRefreshResult struct {
	rows []provider.CatalogModel
	err  error
}

type pickerRefresh struct {
	picker *sessionPicker
	cancel context.CancelFunc
	result <-chan pickerRefreshResult
}

// A refresh belongs to the menu that requested it. Moving to another stage
// cancels the wait or HTTP call without interrupting the foreground turn.
func (r *pickerRefresh) watch(ctx context.Context, p *sessionPicker) {
	if r.picker == p {
		return
	}
	if r.cancel != nil {
		r.cancel()
	}
	*r = pickerRefresh{picker: p}
	if p == nil || p.retryCatalogAt.IsZero() || p.modelClient == nil {
		return
	}
	ctx, r.cancel = context.WithCancel(ctx)
	result := make(chan pickerRefreshResult, 1)
	r.result = result
	go func(when time.Time, client *provider.Client) {
		timer := time.NewTimer(time.Until(when))
		defer timer.Stop()
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		}
		rows, err := client.PickerModels(ctx)
		result <- pickerRefreshResult{rows, err}
	}(p.retryCatalogAt, p.modelClient)
}

func (p *sessionPicker) refreshedModels(rows []provider.CatalogModel) *sessionPicker {
	if len(rows) == 0 && p.modelClient != nil && p.modelClient.Connection != nil && len(p.modelEntries) > 0 {
		rows = p.modelEntries
	}
	next := liveModelChoices(rows, p.modelCurrent, p.modelClient)
	next.queryEditor = p.queryEditor
	if len(p.modelTabs) > 0 {
		next.modelTab = max(0, slices.Index(next.modelTabs, p.modelTabs[p.modelTab]))
	}
	if len(p.all) == 0 && p.query == "" && next.modelTab == 0 {
		return next
	}
	next.filter(p.query)
	next.selected = max(0, min(p.selected, len(next.items)-1))
	if len(p.items) > 0 {
		id := p.items[p.selected].id
		for i, item := range next.items {
			if item.id == id {
				next.selected = i
				break
			}
		}
	}
	next.modelFirst = p.modelFirst + next.selected - p.selected
	return next
}
