package acp

import (
	"encoding/json"
	"gx/internal/model"
	"net/url"
	"strings"
	"unicode/utf8"
)

func toolUpdate(c model.Call, status, result string) object {
	data := object{"sessionUpdate": "tool_call_update", "toolCallId": c.TranscriptID(), "status": "failed"}
	hostedSearch := c.Name == "web_search" && c.HostedName != ""
	if hostedSearch {
		if status == "started" {
			data["title"] = "Searching web"
			c.Arguments = "{}"
		} else {
			result = "Web search failed"
			if status == "completed" {
				result = "Web search completed"
			}
		}
	}
	var input any
	var hasInput bool
	if status == "started" || c.Name == "toolbox" {
		input, hasInput = decodeCardInput(c.Arguments)
		if c.Name == "toolbox" {
			if name, args, ok := shownToolboxRun(input); ok {
				c.Name, input = name, args
			}
		}
	}
	switch status {
	case "started":
		data["sessionUpdate"] = "tool_call"
		data["status"] = "pending"
		alias := model.IsProviderSearchAlias(c.Name)
		if alias {
			c.Name = "web_search"
		}
		data["name"] = c.Name
		if hasInput && maskInput(&input, c.Name, 0) {
			data["rawInput"] = input
		}
		if !hostedSearch {
			args, _ := input.(map[string]any)
			if alias {
				data["title"] = searchAliasTitle(args)
			} else {
				data["title"] = toolActionTitle(c.Name, args)
			}
		}
		meta := object{"internal": c.Name == "toolbox" || c.Name == "read_tool_result"}
		data["_meta"] = object{"fx": object{"toolCall": meta}}
		if c.MCPServer != "" && c.MCPTool != "" {
			setMCPCardIdentity(data, c.MCPServer, c.MCPTool, c.MCPTitle)
		}
		kind := "other"
		switch c.Name {
		case "read_file", "glob_files":
			kind = "read"
		case "grep_files", "web_search":
			kind = "search"
		case "web_fetch":
			kind = "fetch"
		case "write_file", "edit_file":
			kind = "edit"
		case "shell", "terminal", "run_command":
			kind = "execute"
		}
		data["kind"] = kind
	case "completed":
		data["status"] = "completed"
	}
	if result != "" {
		if c.Name == "shell" && status != "started" {
			var snapshot struct {
				State     string  `json:"state"`
				Output    *string `json:"output_delta"`
				Truncated bool    `json:"output_truncated"`
				Notice    *string `json:"notice"`
			}
			if json.Unmarshal([]byte(result), &snapshot) == nil && snapshot.State != "" && snapshot.Output != nil {
				result = shellPreview(*snapshot.Output, snapshot.Truncated, snapshot.Notice)
			}
		}
		data["content"] = []object{{"type": "content", "content": object{"type": "text", "text": result}}}
	}
	return data
}

func shellPreview(output string, truncated bool, notice *string) string {
	const limit = 200
	if strings.ContainsRune(output, 0) || !utf8.ValidString(output) {
		output = "binary or non-utf8 tool output omitted"
	} else {
		if len(output) > limit {
			end := limit
			for !utf8.RuneStart(output[end]) {
				end--
			}
			output = output[:end]
			truncated = true
		}
		if truncated {
			if output != "" && !strings.HasSuffix(output, "\n") {
				output += "\n"
			}
			output += "... output truncated ..."
		}
	}
	if notice != nil {
		output = *notice + "\n" + output
	}
	return output
}

var credentialSeparators = strings.NewReplacer("_", "", "-", "")

func credentialField(key string) bool {
	switch strings.ToLower(credentialSeparators.Replace(key)) {
	case "password", "passwd", "token", "apikey", "secret", "secretkey", "clientsecret", "accesstoken", "refreshtoken", "authtoken", "idtoken", "privatekey", "accesskey", "authorization", "cookie", "setcookie", "credential", "credentials":
		return true
	}
	return false
}

// Work on the decoded display copy. A tool result and the saved request retain their original data.
func maskInput(value *any, tool string, depth int) bool {
	if depth > 256 {
		return false
	}
	switch v := (*value).(type) {
	case map[string]any:
		for k, child := range v {
			if credentialField(k) {
				v[k] = "[REDACTED]"
				continue
			}
			if raw, ok := child.(string); ok && tool == "web_fetch" && k == "url" {
				child = displayURL(raw)
			}
			if !maskInput(&child, tool, depth+1) {
				return false
			}
			v[k] = child
		}
	case []any:
		for i := range v {
			if !maskInput(&v[i], tool, depth+1) {
				return false
			}
		}
	case string:
		*value = model.RedactDiagnostic(v)
	}
	return true
}
func displayURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return "[redacted]"
	}
	query, err := url.ParseQuery(u.RawQuery)
	if err != nil {
		return "[redacted]"
	}
	changed := false
	for k := range query {
		if credentialField(k) {
			query.Set(k, "[redacted]")
			changed = true
		}
	}
	if changed {
		u.RawQuery = strings.ReplaceAll(query.Encode(), "%5Bredacted%5D", "[redacted]")
	}
	if u.User == nil {
		return u.String()
	}
	u.User = nil
	return strings.Replace(u.String(), "://", "://[redacted]@", 1)
}

func setMCPCardIdentity(card object, server, tool, title string) {
	if title == "" {
		title = tool
	}
	card["title"] = title
	card["_meta"] = object{"fx": object{"toolCall": object{"internal": false, "mcp": object{"server": server, "tool": tool}}}}
}
