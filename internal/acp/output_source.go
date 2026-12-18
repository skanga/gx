package acp

import (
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
		if !op.OwnsOutput(handle) {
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
		return model.SafeCallText(model.CommandSourceText(model.RedactDiagnostic(command), root), 120)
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
