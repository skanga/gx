package provider

import (
	"encoding/json"
	"strings"

	"gx/internal/jsonwire"
	"gx/internal/model"
)

// Keep rejected input out of transcripts while preserving the call/result pair.
func functionCall(id, name, raw string, maxDepth int) model.Call {
	args := strings.TrimSpace(raw)
	call := model.Call{ID: id, Name: name, Arguments: "{}"}
	reason := object{"type": "tool_execution_failed", "tool_name": name}
	var value json.RawMessage
	err := json.Unmarshal([]byte(raw), &value)
	switch {
	case err != nil:
		details := object{"received_bytes": len(raw)}
		if syntax, ok := err.(*json.SyntaxError); ok && syntax.Error() != "unexpected end of JSON input" {
			details["failure"], details["error_offset"] = "syntax_error", syntax.Offset-1
			reason["message"] = "Tool arguments were not valid JSON."
			reason["suggestion"] = "Reissue the call with valid JSON. Parsing failed at error_offset."
		} else {
			details["failure"], details["error_offset"] = "truncated", len(raw)
			reason["message"] = "Tool arguments ended before the JSON was complete."
			reason["suggestion"] = "Reissue the complete call with valid JSON arguments."
		}
		reason["details"] = details
	case !jsonwire.ValidWithinDepth(raw, maxDepth):
		reason["details"] = object{"failure": "rejected_value", "received_bytes": len(raw)}
		reason["message"] = "Tool arguments repeated an object key or contained an unsupported value."
		reason["suggestion"] = "Reissue the call with each object key used once and values matching the tool schema."
	case !strings.HasPrefix(args, "{"):
		reason["message"] = "Tool arguments must be a JSON object. The call was not executed."
		reason["suggestion"] = "Reissue the tool call with a JSON object matching the tool schema."
	default:
		call.Arguments = args
		return call
	}
	diagnostic, _ := json.Marshal(object{"error": reason})
	call.ArgumentError = string(diagnostic)
	return call
}
