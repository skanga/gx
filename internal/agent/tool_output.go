package agent

import (
	"fmt"
	"strings"
	"unicode/utf8"

	"gx/internal/model"
	"gx/internal/profile"
	"gx/internal/session"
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
			names[call.ID] = call.Name
		}
		if m.Role != "tool" {
			continue
		}
		if !utf8.ValidString(m.Content) || strings.IndexByte(m.Content, 0) >= 0 {
			m.Content = fmt.Sprintf("binary or non-utf8 tool output omitted (%d bytes)", len(m.Content))
			continue
		}
		name := names[m.ToolCallID]
		if toolOutputFits(name, m.Content, limit) {
			continue
		}
		if len(name) > 128 || name == "" {
			name = "tool"
		}
		marker := fmt.Sprintf("\n... [tool result truncated for %s: original %d bytes; cap is %d bytes]\n", name, len(m.Content), limit)
		prefix := ""
		capacity := limit
		if name != "read_tool_result" {
			handle := session.ResultHandle(m.Content)
			prefix = fmt.Sprintf("<tool_result_preview handle=\"%s\" stored_bytes=\"%d\">\n", handle, len(m.Content))
			marker = "\n</tool_result_preview>\n<tool_result_handle>" + handle + "</tool_result_handle>\nUse read_tool_result with this handle to inspect a byte range or literal query."
			capacity = min(limit, uint64(4096+len(prefix)+len(marker)))
		}
		end := int(capacity) - len(prefix) - len(marker)
		for end > 0 && !utf8.RuneStart(m.Content[end]) {
			end--
		}
		m.Content = prefix + m.Content[:end] + marker
	}
}
