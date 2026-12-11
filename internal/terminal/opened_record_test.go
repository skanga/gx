package terminal

import (
	"strings"
	"testing"

	"gx/internal/agent"
	"gx/internal/model"
	"gx/internal/session"
)

func TestReopenedArchiveRows(t *testing.T) {
	for _, tc := range []struct{ args, kind, target, status, want string }{
		{`{"handle":"T51"}`, "read", "src/client.rs", "completed", "Reopened earlier read of client.rs"},
		{`{"handle":"t7","query":"ping"}`, "search", "ws.ping", "completed", `Reopened earlier search for "ws.ping"`},
		{`{"request":"{\"handle\":\"T9\",\"start_byte\":4097}"}`, "run", "git log --oneline", "completed", "Reopened earlier run of git log"},
		{`{"handle":"T11"}`, "fetch", "https://example.org/protocol/v1/prompt-turn", "completed", "Reopened earlier fetch of prompt-turn · example.org"},
		{`{"handle":"T14"}`, "mcp", "mcp_linear_getIssue", "completed", "Reopened earlier use of Linear to get issue"},
		{`{"handle":"T15"}`, "mcp", "mcp_team_notes_search", "completed", "Reopened earlier use of an MCP tool"},
		{`{"handle":"T1"}`, "mcp", "mcp_s_\x1b[31mboom", "completed", `Reopened earlier use of S to \x1b[31mboom`},
		{`{"handle":"T1"}`, "mcp", "mcp_s_\u009b31mboom", "completed", `Reopened earlier use of S to \u{009b}31mboom`},
		{`{"handle":"T17"}`, "read", "/", "completed", "Reopened an earlier tool call"},
		{`{"request":{"handle":"m3"}}`, "read", "src/client.rs", "completed", "Reopened an earlier turn"},
		{`{"handle":"L2"}`, "", "", "completed", "Reopened an earlier summary"},
		{`{"handle":"T5"}`, "", "", "error", "Couldn't reopen an earlier tool call"},
		{`{"handle":"m5"}`, "", "", "started", "Reopening an earlier turn"},
		{`{"search":"T5"}`, "", "", "completed", ""},
	} {
		id := reopenedID(model.Call{Name: "read_tool_result", Arguments: tc.args})
		got := ReopenedRow(id, tc.status, &session.OpenedRecord{Kind: tc.kind, Target: tc.target})
		if got != tc.want {
			t.Errorf("%s: got %q, want %q", tc.args, got, tc.want)
		}
	}
}

func TestSeparatedArchiveReadsStayOnSeparateRows(t *testing.T) {
	repo := t.TempDir()
	s := session.NewEphemeral(repo)
	var output strings.Builder
	term := Terminal{Agent: &agent.Agent{Session: s}, raw: true, Repo: repo, Out: &output}
	read := model.Call{Name: "read_tool_result", Arguments: `{"handle":"T51"}`}
	term.observeTool(read, "", "completed", "", nil, false)
	term.observeTool(model.Call{Name: "read_file", Arguments: `{"path":"notes.md"}`}, "", "completed", "", nil, false)
	term.observeTool(read, "", "completed", "", nil, false)
	term.observeTool(read, "", "error", "ResultHandleNotFound", nil, false)
	term.observeTool(model.Call{Name: "read_tool_result", Arguments: `{"handle":"M3"}`}, "", "completed", "", nil, false)
	term.flushGroup()
	const rows = "├ Reopened an earlier tool call\n├ Read notes.md\n├ Reopened an earlier tool call\n├ Couldn't reopen an earlier tool call\n└ Reopened an earlier turn"
	if !strings.Contains(strings.ReplaceAll(output.String(), "\r\n", "\n"), rows) {
		t.Fatal(output.String())
	}
}
