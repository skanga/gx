package agent

import (
	"encoding/json"
	"fmt"
	"strings"
	"unicode/utf8"

	"gx/internal/mcp"
	"gx/internal/model"
	"gx/internal/profile"
	"gx/internal/session"
	"gx/internal/workspace"
)

func toolOutputFits(name, text string, limit uint64) bool {
	if limit == 0 {
		limit = profile.DefaultToolBytes
	}
	return uint64(len(text)) <= limit && (len(text) <= 16<<10 || name == "read_tool_result" || name == "skill")
}

// Bound each tool result in the request copy, including results from older sessions.
func projectToolOutput(history []model.Message, limit uint64) {
	if limit == 0 {
		limit = profile.DefaultToolBytes
	}
	names := make(map[string]string)
	for i := range history {
		m := &history[i]
		for _, call := range m.Calls {
			names[call.ID] = workspace.CarriedTool(call).Name
		}
		if m.Gateway != nil {
			for j, raw := range m.Gateway.Parts {
				if uint64(len(raw)) <= min(limit, 16<<10) {
					continue
				}
				result, text, ok := model.ParseGatewayResult(raw)
				if !ok || toolOutputFits("web_search", text, limit) {
					continue
				}
				preview := toolOutputPreview("web_search", text, text, limit)
				result.Output.Type = "text"
				result.Output.Value, _ = json.Marshal(preview)
				m.Gateway.Parts[j], _ = json.Marshal(result)
			}
		}
		if m.Role != "tool" {
			continue
		}
		m.ToolTextLimit = limit
		if !utf8.ValidString(m.Content) || strings.IndexByte(m.Content, 0) >= 0 {
			m.Content = fmt.Sprintf("binary or non-utf8 tool output omitted (%d bytes)", len(m.Content))
			continue
		}
		name := names[m.ToolCallID]
		stored := m.Content
		if strings.HasPrefix(name, "mcp_") {
			mcp.ReplayInlineMedia(m, name)
			start := 0
			if m.ToolImageHandle != "" {
				start = strings.IndexByte(m.Content, '\n') + 1
			}
			if uint64(start) < limit {
				if reduced, ok := mcp.ModelResultWithoutCopies(m.Content[start:], limit-uint64(start)); ok {
					m.Content = m.Content[:start] + reduced
					continue
				}
				if !toolOutputFits(name, m.Content, limit) {
					if preview, ok := mcp.ModelPreview(m.Content[start:], name, session.ResultHandle(stored), limit-uint64(start)); ok {
						m.Content = m.Content[:start] + preview
						continue
					}
				}
			}
		}
		if name == "shell" {
			if preview, ok := shellPreview(m.Content, int(min(limit, 16<<10))); ok {
				m.Content = preview
				continue
			}
		}
		if toolOutputFits(name, m.Content, limit) {
			continue
		}
		m.Content = toolOutputPreview(name, m.Content, stored, limit)
	}
}

func toolOutputPreview(name, text, stored string, limit uint64) string {
	if len(name) > 128 || name == "" {
		name = "tool"
	}
	marker := fmt.Sprintf("\n... [tool result truncated for %s: original %d bytes; cap is %d bytes]\n", name, len(text), limit)
	prefix := ""
	capacity := limit
	if name != "read_tool_result" {
		handle := session.ResultHandle(stored)
		prefix = fmt.Sprintf("<tool_result_preview handle=\"%s\" stored_bytes=\"%d\">\n", handle, len(stored))
		marker = "\n</tool_result_preview>\n<tool_result_handle>" + handle + "</tool_result_handle>\nUse read_tool_result with this handle to inspect a byte range or literal query."
		capacity = min(limit, uint64(4096+len(prefix)+len(marker)))
	}
	end := max(0, int(capacity)-len(prefix)-len(marker))
	for end > 0 && !utf8.RuneStart(text[end]) {
		end--
	}
	return prefix + text[:end] + marker
}

// Project only the output field. Keeping the envelope intact preserves the
// job ID, exit status and diagnostics when a long build log exceeds the cap.
func shellPreview(text string, limit int) (string, bool) {
	var fields map[string]json.RawMessage
	if json.Unmarshal([]byte(text), &fields) != nil || fields["exit_code"] == nil {
		return "", false
	}
	var output string
	if raw := fields["output"]; len(raw) == 0 || raw[0] != '"' || json.Unmarshal(raw, &output) != nil {
		return "", false
	}
	delete(fields, "output")
	// The request carries one copy of the delta. Defaults are implicit for
	// completed captured commands, as in fx's model-facing shell envelope.
	truncated := string(fields["truncated"]) == "true" || string(fields["output_truncated"]) == "true"
	delete(fields, "truncated")
	if !truncated {
		delete(fields, "output_truncated")
	}
	for k, v := range fields {
		if string(v) == "null" {
			delete(fields, k)
		}
	}
	if fields["session_id"] == nil {
		if string(fields["backend"]) == `"captured"` {
			delete(fields, "backend")
		}
		if string(fields["persistence"]) == `"process"` {
			delete(fields, "persistence")
		}
	}
	if len(output) <= limit {
		// Older sessions contain only output. Preserve their text as output_delta.
		fields["output_delta"], _ = json.Marshal(output)
		if compact, err := json.Marshal(fields); err == nil && len(compact) <= limit {
			return string(compact), true
		}
	}
	delete(fields, "output_delta")
	if truncated && fields["full_output_handle"] == nil {
		fields["result_handle"], _ = json.Marshal(session.ResultHandle(text))
	} else if fields["full_output_handle"] == nil {
		fields["full_output_handle"], _ = json.Marshal(session.ShellOutputHandle(output))
	}
	fields["output_truncated"] = json.RawMessage("true")

	render := func(keep int) string {
		projected := output
		if keep < len(output) {
			head := keep / 2
			tail := len(output) - (keep - head)
			for head > 0 && !utf8.RuneStart(output[head]) {
				head--
			}
			for tail < len(output) && !utf8.RuneStart(output[tail]) {
				tail++
			}
			projected = fmt.Sprintf("%s\n[... %d bytes omitted ...]\n%s", output[:head], tail-head, output[tail:])
		}
		fields["output_delta"], _ = json.Marshal(projected)
		raw, _ := json.Marshal(fields)
		return string(raw)
	}
	// Measure encoded JSON, since control characters expand when quoted.
	best := render(0)
	if len(best) > limit {
		return "", false
	}
	for low, high := 1, min(limit, len(output)-1); low <= high; {
		mid := low + (high-low)/2
		candidate := render(mid)
		if len(candidate) <= limit {
			best = candidate
			low = mid + 1
		} else {
			high = mid - 1
		}
	}
	return best, true
}
