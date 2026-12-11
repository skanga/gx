package webfetch

import (
	"context"
	"errors"
	"gx/internal/netdiag"
	"time"
)

func recordFetch(ctx context.Context, h *netdiag.History, start time.Time, resp *Response, err error, subagent bool) {
	call := netdiag.NewCall(ctx, start, "web_fetch_target", subagent)
	call.DurationMS = time.Since(start).Milliseconds()
	if resp != nil {
		call.Status = resp.Status
		call.ResponseBytes = len(resp.Body)
	} else if err != nil {
		var encoding *encodingError
		var redirect *Redirect
		switch {
		case errors.As(err, &encoding):
			call.Status = encoding.status
		case errors.As(err, &redirect): // A cross-host redirect ends this retrieval normally.
		default:
			call.Error = transportErrorName(err)
		}
	}
	h.Record(call)
}
