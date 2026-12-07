package terminal

import (
	"encoding/json"
	"fmt"
	"os"
	"time"

	"gx/internal/mcp"
)

func (t *Terminal) saveTrace() {
	cwd, err := os.Getwd()
	if err == nil {
		var servers []mcp.ServerDiagnostic
		servers, err = t.mcpStatuses.Diagnostics(t.Agent.Profile, cwd, t.Agent.Session.AgentProfile().Servers)
		if err == nil {
			var path string
			path, err = writeTrace(t.Version, servers)
			if err == nil {
				t.print("Trace saved at " + clean(path) + ". Review and redact it before sharing.\n")
				return
			}
		}
	}
	t.print("Could not create trace: " + clean(err.Error()) + "\n")
}

func writeTrace(version string, servers []mcp.ServerDiagnostic) (string, error) {
	now := time.Now().UTC()
	var problems []map[string]any
	for _, server := range servers {
		if server.Issue == "" {
			continue
		}
		p := map[string]any{"type": "problem", "kind": "mcp_server", "name": server.Name, "issue": server.Issue}
		if server.Error != "" {
			p["error"] = server.Error
		}
		if server.Reason != "" {
			p["reason"] = server.Reason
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
	rows = append(rows, map[string]any{"type": "runtime_context", "mcp_servers": len(servers)})
	for _, server := range servers {
		rows = append(rows, struct {
			Type string `json:"type"`
			mcp.ServerDiagnostic
		}{"mcp_server", server})
	}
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
