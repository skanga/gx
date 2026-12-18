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
		result = cardPreview(c.Name, status, result)
		data["content"] = []object{{"type": "content", "content": object{"type": "text", "text": result}}}
	}
	return data
}

func cardPreview(name, status, result string) string {
	if name == "shell" && status != "started" {
		if preview, ok := shellSnapshotPreview(result); ok {
			return preview
		}
	}
	preview, _ := toolPreview(result, status != "completed")
	return preview
}

// Read only the exact snapshot keys. A malformed snapshot still has a
// generic preview, just like a permission error or other non-shell result.
func shellSnapshotPreview(result string) (string, bool) {
	var fields map[string]json.RawMessage
	if json.Unmarshal([]byte(result), &fields) != nil {
		return "", false
	}
	var state, output, notice *string
	if json.Unmarshal(fields["state"], &state) != nil || state == nil ||
		json.Unmarshal(fields["output_delta"], &output) != nil || output == nil {
		return "", false
	}
	var truncated bool
	if raw := fields["output_truncated"]; raw != nil {
		if string(raw) == "null" || json.Unmarshal(raw, &truncated) != nil {
			return "", false
		}
	}
	if raw := fields["notice"]; raw != nil && json.Unmarshal(raw, &notice) != nil {
		return "", false
	}
	return shellPreview(*output, truncated, notice), true
}

const omittedOutput = "binary or non-utf8 tool output omitted"

func toolPreview(output string, failure bool) (string, bool) {
	const limit = 200
	if strings.ContainsRune(output, 0) || !utf8.ValidString(output) {
		return omittedOutput, false
	}
	if len(output) <= limit {
		return output, false
	}
	if failure {
		var fields map[string]json.RawMessage
		var problem map[string]json.RawMessage
		var kind string
		if json.Unmarshal([]byte(output), &fields) == nil &&
			json.Unmarshal(fields["error"], &problem) == nil &&
			json.Unmarshal(problem["type"], &kind) == nil &&
			(kind == "tool_permission_denied" || kind == "tool_review_held") {
			return output, false
		}
	}
	end := limit
	for !utf8.RuneStart(output[end]) {
		end--
	}
	return output[:end], true
}

func shellPreview(output string, truncated bool, notice *string) string {
	preview, clipped := toolPreview(output, false)
	if clipped || truncated && preview == output {
		if preview != "" && !strings.HasSuffix(preview, "\n") {
			preview += "\n"
		}
		preview += "... output truncated ..."
	}
	if notice != nil {
		preview = *notice + "\n" + preview
	}
	return preview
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
