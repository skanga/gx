package terminal

import "gx/internal/netdiag"

// The session counters span the process. Retain failures separately so later
// successful fetches cannot displace the evidence for an earlier failure.
func networkTraceRows() ([]any, []any) {
	snap := netdiag.Process.Snapshot()
	totals, recent, failed := snap.Totals, snap.Recent, snap.Failed
	count := len(recent)
	errors := 0
	var totalMS, maxMS, minMS int64
	for i, c := range recent {
		if c.Failed() {
			errors++
		}
		totalMS += c.DurationMS
		maxMS = max(maxMS, c.DurationMS)
		if i == 0 || c.DurationMS < minMS {
			minMS = c.DurationMS
		}
	}
	summary := map[string]any{"type": "network", "os_errors": snap.OSErrorCount, "turns_retained": len(snap.Turns), "turns_evicted": snap.Evicted, "retained": count, "errors": errors, "ok": count - errors, "session": totals, "complete": totals.Calls == uint64(count), "kept_failures": len(failed)}
	if count > 0 {
		summary["avg_ms"], summary["min_ms"], summary["max_ms"] = totalMS/int64(count), minMS, maxMS
		if totals.Calls > uint64(count) {
			summary["oldest_retained_at"] = recent[0].At
			summary["oldest_retained_at_ms"] = recent[0].AtMS
		}
	}
	rows := []any{summary}
	for _, turn := range snap.Turns {
		rows = append(rows, struct {
			Type string `json:"type"`
			netdiag.Turn
		}{"network_turn", turn})
	}
	var problems []any
	for i := len(failed) - 1; i >= 0 && len(problems) < 3; i-- {
		problems = append(problems, map[string]any{"type": "problem", "kind": "network_call", "call": failed[i]})
	}
	appendCalls := func(kind string, calls []netdiag.NetworkCall) {
		for _, c := range calls {
			rows = append(rows, struct {
				Type string `json:"type"`
				netdiag.NetworkCall
			}{kind, c})
		}
	}
	appendCalls("network_call", recent)
	appendCalls("failed_network_call", failed)
	type osErrorRow struct {
		Type string `json:"type"`
		Kind string `json:"kind,omitempty"`
		netdiag.OSError
	}
	for _, note := range snap.OSErrors {
		rows = append(rows, osErrorRow{Type: "os_error", OSError: note})
	}
	for i := len(snap.OSErrors) - 1; i >= max(0, len(snap.OSErrors)-3); i-- {
		problems = append(problems, osErrorRow{Type: "problem", Kind: "os_error", OSError: snap.OSErrors[i]})
	}
	return rows, problems
}
