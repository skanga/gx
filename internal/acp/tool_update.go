package acp

import (
	"encoding/json"
	"gx/internal/model"
	"net/url"
	"strings"
)

func toolUpdate(c model.Call, status, result string) object {
	data := object{"sessionUpdate": "tool_call_update", "toolCallId": c.ID, "title": c.Name, "status": "failed"}
	switch status {
	case "started":
		data["sessionUpdate"] = "tool_call"
		data["status"] = "pending"
		data["name"] = c.Name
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
		if json.Valid([]byte(c.Arguments)) {
			var input any
			d := json.NewDecoder(strings.NewReader(c.Arguments))
			d.UseNumber()
			if d.Decode(&input) == nil && maskInput(&input, c.Name, 0) {
				data["rawInput"] = input
			}
		}
	case "completed":
		data["status"] = "completed"
	}
	if result != "" {
		data["content"] = []object{{"type": "content", "content": object{"type": "text", "text": result}}}
	}
	return data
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
