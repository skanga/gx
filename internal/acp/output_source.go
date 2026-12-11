package acp

import (
	"encoding/json"
	"strings"

	"gx/internal/model"
	"gx/internal/session"
)

// Only earlier tool receipts can name the source of a saved-output read.
// Search backwards because distinct commands may save identical bytes.
func nameOutputSource(card object, operations []session.Operation, root string) {
	if card["name"] != "read_tool_result" {
		return
	}
	args, _ := cardObject(card["rawInput"])
	if request, exists := args["request"]; exists {
		args, _ = cardObject(request)
	}
	handle, _ := args["handle"].(string)
	handle = strings.Trim(handle, " \t\r\n")
	title, _ := card["title"].(string)
	if handle == "" || !(strings.HasPrefix(title, "Reading more") || strings.HasPrefix(title, "Searching command output") || strings.HasPrefix(title, "Searching saved output")) {
		return
	}
	for i := len(operations) - 1; i >= 0; i-- {
		op := &operations[i]
		if !ownsOutput(op, handle) {
			continue
		}
		name := outputSourceLabel(op.Call, root)
		if name == "" {
			continue
		}
		if query, _ := args["query"].(string); query != "" {
			card["title"] = "Searching " + name + " output for \"" + model.SafeCallText(query, 60) + "\""
		} else {
			card["title"] = "Reading more output from " + name
		}
		return
	}
}

func ownsOutput(op *session.Operation, handle string) bool {
	if legacy := op.Legacy; legacy != nil {
		if legacy.Replay == handle || (legacy.ResultMetadata != nil && legacy.Handle == handle) {
			return true
		}
	}
	if details := op.CheckpointCommand; details != nil {
		if details.Handle != nil && *details.Handle == handle {
			return true
		}
		if replay := details.Replay; replay != nil && replay.Handle != nil && string(*replay.Handle) == handle {
			return true
		}
	}
	if op.Status != "completed" && op.Status != "error" {
		return false
	}
	if strings.HasPrefix(handle, "result-") {
		return session.ResultHandle(op.Result) == handle
	}
	if op.HasShellResult() {
		var snapshot struct {
			Handle    string  `json:"full_output_handle"`
			Output    *string `json:"output"`
			Truncated bool
		}
		if json.Unmarshal([]byte(op.Result), &snapshot) == nil {
			return snapshot.Handle == handle || (strings.HasPrefix(handle, "shell-output-") && snapshot.Output != nil && !snapshot.Truncated && session.ShellOutputHandle(*snapshot.Output) == handle)
		}
	}
	return false
}

func outputSourceLabel(call model.Call, root string) string {
	input, _ := decodeCardInput(call.Arguments)
	args, _ := cardObject(input)
	var label string
	action, _ := args["action"].(string)
	switch call.Name {
	case "shell", "monitor", "run_command":
		if call.Name == "shell" && action != "run" || call.Name == "monitor" && action != "start" {
			return ""
		}
		command, _ := args["command"].(string)
		return model.SafeCallText(commandSourceText(model.RedactDiagnostic(command), root), 120)
	case "read_file", "edit_file", "write_file":
		label, _ = args["path"].(string)
	case "web_fetch":
		if raw, ok := args["url"].(string); ok {
			label = displayURL(raw)
		}
	default:
		if _, builtin := toolActionTitles[call.Name]; !builtin && call.Name != "read_tool_result" && !model.IsProviderSearchAlias(call.Name) {
			label = call.Name
		}
	}
	return model.SafeCallText(model.RedactDiagnostic(label), 120)
}

// Project a command the same way for the live card and a later session load.
// Root matches must span a path component, including inside quoted arguments.
func commandSourceText(command, root string) string {
	const prefix = "cd . &&"
	if rest, ok := strings.CutPrefix(command, prefix); ok {
		if trimmed := strings.TrimLeft(rest, " \t\n"); trimmed != rest && trimmed != "" {
			command = trimmed
		}
	}
	root = strings.TrimRight(root, "/")
	const limit = 120
	command = command[:min(len(command), limit*limit)]
	var out strings.Builder
	newline := false
	for i := 0; i < len(command) && out.Len() <= limit; {
		c := command[i]
		if c == '\r' || c == '\n' {
			newline = true
			i++
			continue
		}
		if newline {
			if c == ' ' || c == '\t' {
				i++
				continue
			}
			if out.Len() > 0 {
				out.WriteByte(' ')
			}
			newline = false
		}
		if c == '/' && (i == 0 || !pathTokenByte(command[i-1])) && strings.HasPrefix(root, "/") && strings.HasPrefix(command[i:], root) {
			end := i + len(root)
			if end == len(command) || command[end] == '/' || !pathTokenByte(command[end]) {
				out.WriteByte('.')
				i = end
				continue
			}
		}
		out.WriteByte(c)
		i++
	}
	return out.String()
}

func pathTokenByte(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.IndexByte("/-._~", c) >= 0
}
