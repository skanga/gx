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
	"gx/internal/session"
)

func (t *Terminal) saveTrace(ctx context.Context) {
	t.print("Preparing trace…\n")
	cwd, err := os.Getwd()
	if err == nil {
		var servers []mcp.ServerDiagnostic
		servers, err = t.mcpStatuses.Diagnostics(t.Agent.Profile, cwd, t.Agent.Session.AgentProfile().Servers)
		if err == nil {
			var path string
			counts, recent, held := t.Agent.ReviewTraces()
			path, err = writeTrace(t.Version, servers, t.counters.snapshot(), counts, recent, held, t.Agent.Session.Operations())
			if err == nil {
				t.print(traceNotice(ctx, runtime.GOOS, path) + "\n")
				return
			}
		}
	}
	t.print("Could not create trace: " + clean(err.Error()) + "\n")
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

func writeTrace(version string, servers []mcp.ServerDiagnostic, stats renderStats, counts agent.ReviewCounts, recent, held []agent.ReviewTrace, operations []session.Operation) (string, error) {
	now := time.Now().UTC()
	events, dropped := mcp.SignInEvents()
	latest := make(map[string]string)
	for _, event := range events {
		if event.Kind == "needs_login" || event.Kind == "sign_in_failed" {
			latest[event.Server] = event.Reason
		}
	}
	network, problems := networkTraceRows()
	toolCalls, toolProblems := toolTraceRows(operations)
	problems = append(problems, toolProblems...)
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
	total := counts.Reviews + counts.Reused
	rows = append(rows, map[string]any{"type": "auto_reviews", "reviews": counts.Reviews, "reused": counts.Reused, "outcomes": counts.Outcomes, "held_retained": len(held), "held_complete": total-counts.Outcomes["clear"] <= len(held), "recent_retained": len(recent), "recent_complete": total <= len(recent)})
	for _, group := range []struct {
		kind    string
		reviews []agent.ReviewTrace
	}{{"held_auto_review", held}, {"auto_review", recent}} {
		for _, review := range group.reviews {
			rows = append(rows, struct {
				Type string `json:"type"`
				agent.ReviewTrace
			}{group.kind, review})
		}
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

// The recent-call window and the problem list have independent limits in fx.
// Walking backwards keeps older failures visible even after many successes.
func toolTraceRows(operations []session.Operation) (recent, problems []any) {
	type call struct {
		Name    string `json:"name"`
		ID      string `json:"call_id,omitempty"`
		Outcome string `json:"outcome"`
		Cause   string `json:"cause,omitempty"`
	}
	for i := len(operations) - 1; i >= 0 && (len(recent) < 64 || len(problems) < 5); i-- {
		op := &operations[i]
		if op.Call.ProviderExecuted {
			continue
		}
		row := call{Name: model.RedactDiagnostic(op.Call.Name), ID: model.RedactDiagnostic(op.Call.ID)}
		switch op.Status {
		case "completed", "success":
			row.Outcome = "succeeded"
		case "denied":
			row.Outcome = "rejected"
		case "error":
			row.Outcome = "tool_failed"
			if op.CommandResult != nil {
				row.Outcome = "command_failed"
			}
			if (op.Call.MCPTool != "" || strings.HasPrefix(op.Call.Name, "mcp_")) && strings.HasPrefix(op.DisplayError, "arguments rejected:") {
				row.Cause = model.RedactDiagnostic(op.DisplayError)
			}
		case "cancelled", "uncertain":
			row.Outcome = "runtime_failed"
		default:
			continue
		}
		if len(recent) < 64 {
			recent = append(recent, struct {
				Type string `json:"type"`
				call
			}{"tool_call", row})
		}
		if row.Outcome != "succeeded" && len(problems) < 5 {
			problems = append(problems, map[string]any{"type": "problem", "kind": "tool_call", "call": row})
		}
	}
	slices.Reverse(recent)
	return recent, problems
}
