package terminal

import "gx/internal/webfetch"

type traceFetchCall struct {
	Kind         string `json:"kind"`
	Model        string `json:"model"`
	InputTokens  uint64 `json:"input_tokens"`
	OutputTokens uint64 `json:"output_tokens"`
	webfetch.NetworkCall
}

// The session counters span the process. Retain failures separately so later
// successful fetches cannot displace the evidence for an earlier failure.
func fetchTraceRows() ([]any, []map[string]any) {
	totals, recent, failed := webfetch.NetworkDiagnostics()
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
	summary := map[string]any{"type": "network", "scope": "web_fetch_target", "retained": count, "errors": errors, "ok": count - errors, "session": totals, "complete": totals.Calls == uint64(count), "kept_failures": len(failed)}
	if count > 0 {
		summary["avg_ms"], summary["min_ms"], summary["max_ms"] = totalMS/int64(count), minMS, maxMS
		if totals.Calls > uint64(count) {
			summary["oldest_retained_at"] = recent[0].At
			summary["oldest_retained_at_ms"] = recent[0].AtMS
		}
	}
	rows := []any{summary}
	var problems []map[string]any
	for i := len(failed) - 1; i >= 0 && len(problems) < 3; i-- {
		problems = append(problems, map[string]any{"type": "problem", "kind": "network_call", "call": traceFetchCall{Kind: "web_fetch_target", NetworkCall: failed[i]}})
	}
	appendCalls := func(kind string, calls []webfetch.NetworkCall) {
		for _, c := range calls {
			rows = append(rows, struct {
				Type string `json:"type"`
				traceFetchCall
			}{kind, traceFetchCall{Kind: "web_fetch_target", NetworkCall: c}})
		}
	}
	appendCalls("network_call", recent)
	appendCalls("failed_network_call", failed)
	return rows, problems
}
