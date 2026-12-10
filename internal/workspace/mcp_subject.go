package workspace

import (
	"encoding/json"
	"strings"

	"gx/internal/gateway"
	"gx/internal/mcp"
	"gx/internal/model"
)

// The result envelope starts with the server name. Read only that field so a
// large or truncated result body does not affect the tool's display identity.
func mcpResultServer(result string) string {
	d := json.NewDecoder(strings.NewReader(result))
	if token, _ := d.Token(); token != json.Delim('{') {
		return ""
	}
	if token, _ := d.Token(); token != "server" {
		return ""
	}
	var server string
	if err := d.Decode(&server); err != nil {
		return ""
	}
	return server
}

// MCPSubject names the tool in terminal-safe words for live calls and saved records.
func MCPSubject(call model.Call, result string) string {
	const unknown = "an MCP tool"
	server, tool := call.MCPServer, call.MCPTool
	if server == "" || tool == "" {
		alias, prefixed := strings.CutPrefix(call.Name, "mcp_")
		if !prefixed || len(call.Name) >= 64 {
			return unknown
		}
		server = mcpResultServer(result)
		var ok bool
		if server != "" {
			tool, ok = strings.CutPrefix(alias, mcp.AliasSegment(server)+"_")
		}
		if !ok {
			if strings.Count(alias, "_") != 1 {
				return unknown
			}
			server, tool, _ = strings.Cut(alias, "_")
		}
	}
	if server == "" || tool == "" {
		return unknown
	}
	n := len(server)
	if len(tool) > n+1 && tool[n] == '_' && strings.EqualFold(mcp.AliasSegment(tool[:n]), mcp.AliasSegment(server)) {
		tool = tool[n+1:]
	}
	var words strings.Builder
	space := false
	for i := 0; i < len(tool); i++ {
		c := tool[i]
		if c == '_' {
			space = true
			continue
		}
		if c >= 'A' && c <= 'Z' {
			if i > 0 {
				prev := tool[i-1]
				space = space || prev >= 'a' && prev <= 'z' || prev >= '0' && prev <= '9' ||
					prev >= 'A' && prev <= 'Z' && i+1 < len(tool) && tool[i+1] >= 'a' && tool[i+1] <= 'z'
			}
			c += 'a' - 'A'
		}
		if space && words.Len() > 0 {
			words.WriteByte(' ')
		}
		words.WriteByte(c)
		space = false
	}
	if words.Len() == 0 {
		return unknown
	}
	if server[0] >= 'a' && server[0] <= 'z' {
		server = string(server[0]-'a'+'A') + server[1:]
	}
	return gateway.SafeLine(server + " to " + words.String())
}
