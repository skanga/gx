package workspace

import (
	"strings"
	"testing"

	"gx/internal/model"
)

func TestMCPActivitySubject(t *testing.T) {
	for _, tc := range []struct{ alias, server, tool, result, want string }{
		{"mcp_linear_getIssue", "", "", "", "Linear to get issue"},
		{"mcp_my_srv_echo", "", "", "", "an MCP tool"},
		{"mcp_team_notes_search", "", "", `{"server":"team notes","result":{`, "Team notes to search"},
		{"mcp_slack_slack_read_thread", "", "", `{"server":"slack"}`, "Slack to read thread"},
		{"mcp_my_srv_echo", "my_srv", "echo", "", "My_srv to echo"},
		{"mcp_bad_name_search", "", "", `{"server":"bad\u001bname"}`, `Bad\x1bname to search`},
		{"mcp_a_b_c_2", "a", "b_c", "", "A to b c"},
		{"mcp_fixture_caf___list", "fixture", "café_list", "", "Fixture to café list"},
		{"mcp_fixture_list", "fixture", "list__v2_GetHTTPStatus_", "", "Fixture to list v2 get http status"},
		{"mcp_fixture_" + strings.Repeat("a", 52), "", "", `{"server":"fixture"}`, "an MCP tool"},
	} {
		got := mcpSubject(model.Call{Name: tc.alias, MCPServer: tc.server, MCPTool: tc.tool}, tc.result)
		if got != tc.want {
			t.Errorf("%s: got %q, want %q", tc.alias, got, tc.want)
		}
	}
}
