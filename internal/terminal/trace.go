package terminal

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"runtime"
	"slices"
	"strings"
	"time"

	"gx/internal/agent"
	"gx/internal/mcp"
	"gx/internal/model"
	"gx/internal/permissions"
	"gx/internal/session"
)

func (t *Terminal) saveTrace(ctx context.Context) {
	t.print("Preparing trace…\n")
	t.print(t.createTrace(ctx) + "\n")
}

func (t *Terminal) createTrace(ctx context.Context) string {
	cwd, err := os.Getwd()
	if err == nil {
		var servers []mcp.ServerDiagnostic
		servers, err = t.mcpStatuses.Diagnostics(t.Agent.Profile, cwd, t.Agent.Session.AgentProfile().Servers)
		if err == nil {
			var path string
			counts, recent, held := t.Agent.ReviewTraces()
			path, err = writeTrace(t.Version, servers, t.counters.snapshot(), counts, recent, held, t.Agent.SessionGrants(), t.Agent.Session.ToolTraceHistory(), t.Agent.Session.TitleReport(t.sessionTitles))
			if err == nil {
				return traceNotice(ctx, runtime.GOOS, path)
			}
		}
	}
	return "Could not create trace: " + clean(err.Error())
}

func traceNotice(ctx context.Context, platform, path string) string {
	const review = ". Review and redact it before sharing."
	saved := "Trace saved at " + clean(path) + review
	if platform != "darwin" {
		return saved
	}
	if copyClipboardFile(ctx, path) {
		return "Trace copied to clipboard" + review
	}
	return "Clipboard copy failed. " + saved
}

func writeTrace(version string, servers []mcp.ServerDiagnostic, stats renderStats, counts agent.ReviewCounts, recent, held []agent.ReviewTrace, grants []permissions.Grant, history session.TraceHistory, title session.TitleReport) (string, error) {
	now := time.Now().UTC()
	events, dropped := mcp.SignInEvents()
	latest := make(map[string]string)
	for _, event := range events {
		if event.Kind == "needs_login" || event.Kind == "sign_in_failed" {
			latest[event.Server] = event.Reason
		}
	}
	network, problems := networkTraceRows()
	toolCalls, toolProblems := toolTraceRows(history)
	problems = append(problems, toolProblems...)
	if g := title.Generation; g.Status == "failed" || g.Status == "dropped" {
		p := map[string]string{"type": "problem", "kind": "session_title", "status": g.Status}
		if g.Reason != "" {
			p["reason"] = g.Reason
		}
		if g.Detail != "" {
			p["detail"] = g.Detail
		}
		problems = append(problems, p)
	}
	var interruption map[string]any
	if stopped := history.Interrupted; stopped != nil {
		names := make([]string, len(stopped.Completed))
		for i, name := range stopped.Completed {
			names[i] = traceToolName(name)
		}
		interruption = map[string]any{"type": "interrupted_turn", "completed_tools": names}
		problem := map[string]any{"type": "problem", "kind": "interrupted_turn", "completed_tools": len(names)}
		if c := stopped.Call; c != nil {
			name := traceToolName(c.Name)
			interruption["in_flight_tool"] = name
			problem["in_flight_tool"] = name
			if c.Arguments != "" {
				excerpt := toolExcerpt(c.Arguments, 1200, false)
				interruption["in_flight_args"] = excerpt.head
				interruption["in_flight_args_bytes"] = excerpt.total
			}
		}
		problems = append(problems, problem)
	}
	for _, server := range servers {
		if server.Issue == "" {
			continue
		}
		p := map[string]any{"type": "problem", "kind": "mcp_server", "name": server.Name, "issue": server.Issue}
		if server.Error != "" {
			p["error"] = server.Error
		}
		if reason := latest[server.Name]; server.NeedsLogin && reason != "" {
			p["reason"] = reason
		}
		problems = append(problems, p)
	}
	rows := []any{
		map[string]any{"type": "gx_trace", "format_version": 1, "gx_version": version, "written_at": now.Format(time.RFC3339Nano), "written_at_ms": now.UnixMilli()},
		map[string]any{"type": "problems", "count": len(problems)},
	}
	for _, p := range problems {
		rows = append(rows, p)
	}
	rows = append(rows, map[string]any{"type": "runtime_context", "mcp_servers": len(servers), "metrics": stats})
	for _, server := range servers {
		rows = append(rows, struct {
			Type string `json:"type"`
			mcp.ServerDiagnostic
		}{"mcp_server", server})
	}
	rows = append(rows, map[string]any{"type": "mcp_sign_ins", "capacity": mcp.SignInHistoryCapacity, "retained": len(events), "dropped": dropped})
	for _, event := range events {
		rows = append(rows, struct {
			Type string `json:"type"`
			mcp.SignInEvent
		}{"mcp_sign_in_event", event})
	}
	rows = append(rows, map[string]any{"type": "permissions", "grants": len(grants)})
	for _, grant := range grants {
		tool, target := grant.TraceScope()
		rows = append(rows, map[string]string{"type": "permission_grant", "tool": traceToolName(tool), "target": maskedTraceSlice(target, 0, len(target), traceSecretSpans(target))})
	}
	total := counts.Reviews + counts.Reused
	rows = append(rows, map[string]any{"type": "auto_reviews", "reviews": counts.Reviews, "reused": counts.Reused, "outcomes": counts.Outcomes, "held_retained": len(held), "held_complete": total-counts.Outcomes["clear"] <= len(held), "recent_retained": len(recent), "recent_complete": total <= len(recent)})
	for _, group := range []struct {
		kind    string
		reviews []agent.ReviewTrace
	}{{"held_auto_review", held}, {"auto_review", recent}} {
		for _, review := range group.reviews {
			review.Tool = traceToolName(review.Tool)
			rows = append(rows, struct {
				Type string `json:"type"`
				agent.ReviewTrace
			}{group.kind, review})
		}
	}
	title.Title = maskedTraceSlice(title.Title, 0, len(title.Title), traceSecretSpans(title.Title))
	rows = append(rows, struct {
		Type string `json:"type"`
		session.TitleReport
	}{"session_title", title})
	if interruption != nil {
		rows = append(rows, interruption)
	}
	rows = append(rows, toolCalls...)
	rows = append(rows, network...)
	rows = append(rows, map[string]any{"type": "end", "records": len(rows)})
	f, err := os.CreateTemp("", fmt.Sprintf("gx-trace-%s-*.jsonl", now.Format("2006-01-02-150405")))
	if err != nil {
		return "", err
	}
	enc := json.NewEncoder(f)
	for _, row := range rows {
		if err = enc.Encode(row); err != nil {
			break
		}
	}
	closeErr := f.Close()
	if err == nil {
		err = closeErr
	}
	if err != nil {
		os.Remove(f.Name())
		return "", err
	}
	return f.Name(), nil
}

type traceCall struct {
	Source          string `json:"source"`
	SubagentID      int    `json:"subagent_id,omitempty"`
	SubagentSession string `json:"subagent_session,omitempty"`
	At              string `json:"at,omitempty"`
	AtMS            int64  `json:"at_ms,omitempty"`
	DurationMS      *int64 `json:"duration_ms,omitempty"`
	Args            string `json:"args,omitempty"`
	ArgsTail        string `json:"args_tail,omitempty"`
	ArgsBytes       int    `json:"args_bytes,omitempty"`
	ArgsOmitted     int    `json:"args_omitted_bytes,omitempty"`
	Result          string `json:"result,omitempty"`
	ResultPreview   string `json:"result_preview,omitempty"`
	ResultTail      string `json:"result_tail,omitempty"`
	ResultBytes     int    `json:"result_bytes,omitempty"`
	ResultOmitted   int    `json:"result_omitted_bytes,omitempty"`
	Type            string `json:"type,omitempty"`
	Name            string `json:"name"`
	ID              string `json:"call_id,omitempty"`
	Outcome         string `json:"outcome"`
	Cause           string `json:"cause,omitempty"`
	FailureKept     bool   `json:"failure_kept,omitempty"`
}

func traceOutcome(op *session.Operation) string {
	if op.Call.ProviderExecuted {
		return ""
	}
	switch op.Status {
	case "completed", "success":
		return "succeeded"
	case "invalid", "denied":
		return "rejected"
	case "error":
		if op.CommandResult != nil {
			return "command_failed"
		}
		return "tool_failed"
	case "cancelled", "uncertain":
		return "runtime_failed"
	default:
		return ""
	}
}

func traceOutcomeCounts() map[string]int {
	return map[string]int{"succeeded": 0, "rejected": 0, "command_failed": 0, "tool_failed": 0, "runtime_failed": 0}
}

// fx keeps independent windows for calls and failures. Count older calls
// without retaining their rows so the summary describes the entire session.
func toolTraceRows(history session.TraceHistory) (rows, problems []any) {
	const recentLimit, failureLimit, problemLimit = 64, 32, 5
	operations, unavailable := history.Operations, history.UnavailableChildren
	var recent, failed []traceCall
	window, lifetime := traceOutcomeCounts(), traceOutcomeCounts()
	total := 0
	var windowMS, totalMS int64
	windowTimed, sessionTimed := true, true
	for i := len(operations) - 1; i >= 0; i-- {
		record := &operations[i]
		op := &record.Operation
		outcome := traceOutcome(op)
		if outcome == "" {
			continue
		}
		total++
		lifetime[outcome]++
		// Imported receipts and crash recovery can lack one or both timestamps.
		validStart := op.StartedAtMS > 0 && op.StartedAtMS <= 253402300799999
		timed := validStart && op.FinishedAtMS >= op.StartedAtMS && op.FinishedAtMS <= 253402300799999
		var elapsed int64
		if timed {
			elapsed = op.FinishedAtMS - op.StartedAtMS
			totalMS += elapsed
		} else {
			sessionTimed = false
		}
		keepFailure := outcome != "succeeded" && len(failed) < failureLimit
		if len(recent) >= recentLimit && !keepFailure {
			continue
		}
		row := traceCall{Source: "parent", Name: model.RedactDiagnostic(traceToolName(op.Call.Name)), ID: model.RedactDiagnostic(op.Call.ID), Outcome: outcome}
		if record.SubagentID != 0 {
			row.Source = "subagent"
			row.SubagentID = record.SubagentID
			row.SubagentSession = record.SubagentSession
		}
		if validStart {
			row.AtMS = op.StartedAtMS
			row.At = time.UnixMilli(row.AtMS).UTC().Format("2006-01-02T15:04:05.000Z")
		}
		if timed {
			row.DurationMS = &elapsed
		}
		if outcome == "tool_failed" && (op.Call.MCPTool != "" || strings.HasPrefix(op.Call.Name, "mcp_")) && (strings.HasPrefix(op.DisplayError, "arguments rejected:") || op.DisplayError == "the server rejected the call's parameters (-32602)") {
			row.Cause = model.RedactDiagnostic(op.DisplayError)
		}
		if keepFailure {
			if len(problems) < problemLimit {
				problems = append(problems, map[string]any{"type": "problem", "kind": "tool_call", "call": row})
			}
			row.Type = "failed_tool_call"
			failed = append(failed, row.withPayload(op, true))
		}
		if len(recent) < recentLimit {
			row.Type = "tool_call"
			row.FailureKept = keepFailure && row.ID != ""
			recent = append(recent, row.withPayload(op, false))
			window[outcome]++
			windowMS += elapsed
			windowTimed = windowTimed && timed
		}
	}
	sessionTotals := map[string]any{"calls": total, "outcomes": lifetime}
	summary := map[string]any{"type": "tool_calls", "retained": len(recent), "web_search_retained": len(history.WebSearchStatuses), "outcomes": window,
		"session": sessionTotals, "complete": total == len(recent),
		"failed_retained": len(failed), "failed_complete": total-lifetime["succeeded"] == len(failed)}
	if unavailable != 0 {
		summary["unavailable_child_histories"] = unavailable
		summary["complete"] = false
		summary["failed_complete"] = false
	}
	if windowTimed && unavailable == 0 {
		summary["total_ms"] = windowMS
	}
	if sessionTimed && unavailable == 0 {
		sessionTotals["total_ms"] = totalMS
	}
	rows = append(rows, summary)
	for _, row := range slices.Backward(recent) {
		rows = append(rows, row)
	}
	for _, status := range history.WebSearchStatuses {
		rows = append(rows, map[string]string{"type": "web_search_call", "status": status})
	}
	for _, row := range slices.Backward(failed) {
		rows = append(rows, row)
	}
	return rows, problems
}

func traceToolName(name string) string {
	if model.IsProviderSearchAlias(name) {
		return "web_search"
	}
	return name
}
