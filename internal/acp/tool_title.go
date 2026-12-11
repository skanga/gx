package acp

import (
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/rivo/uniseg"

	"gx/internal/model"
)

var toolActionTitles = map[string]string{
	"edit_file": "Editing", "write_file": "Writing", "read_file": "Reading",
	"glob_files": "Matching", "grep_files": "Searching", "web_fetch": "Fetching",
	"web_search": "Searching", "shell": "Running", "monitor": "Monitoring",
	"install_skill": "Installing skill", "ask_user_question": "Asking", "vision": "Inspecting",
	"toolbox": "Using", "subagent": "Managing",
}

func decodeCardInput(raw string) (any, bool) {
	if !json.Valid([]byte(raw)) {
		return nil, false
	}
	d := json.NewDecoder(strings.NewReader(raw))
	d.UseNumber()
	var input any
	err := d.Decode(&input)
	return input, err == nil
}

func cardObject(value any) (map[string]any, bool) {
	if text, ok := value.(string); ok {
		value, _ = decodeCardInput(text)
	}
	fields, ok := value.(map[string]any)
	return fields, ok
}

// Editors see the tool a toolbox run names, including tools which the
// current installation cannot execute when reopening an older session.
func shownToolboxRun(input any) (string, map[string]any, bool) {
	fields, _ := input.(map[string]any)
	name, _ := fields["run"].(string)
	if strings.Trim(name, " \t\r\n") == "" {
		return "", nil, false
	}
	for _, key := range []string{"open", "search", "resource", "server", "offset", "kind", "limit", "cursor"} {
		if _, exists := fields[key]; exists {
			return "", nil, false
		}
	}
	if args, exists := fields["arguments"]; exists {
		object, ok := cardObject(args)
		return name, object, ok
	}
	return name, map[string]any{}, true
}

func toolActionTitle(name string, args map[string]any) string {
	action, _ := args["action"].(string)
	switch name {
	case "shell":
		switch action {
		case "interact":
			if chars, _ := args["chars"].(string); chars != "" {
				return "Sending input to"
			}
			return "Waiting for"
		case "stop":
			return "Stopping"
		}
	case "monitor":
		switch action {
		case "start":
			return "Starting monitor"
		case "list":
			return "Listing"
		case "stop":
			return "Stopping monitor"
		}
	case "toolbox":
		return toolboxActionTitle(args)
	case "subagent":
		return subagentActionTitle(args)
	case "read_tool_result":
		return savedOutputTitle(args)
	}
	if title, ok := toolActionTitles[name]; ok {
		return title
	}
	return name
}

func toolboxActionTitle(args map[string]any) string {
	_, open := args["open"]
	resource, hasResource := args["resource"]
	offset, hasOffset := args["offset"]
	if open && (hasResource || hasOffset) {
		path, ok := resource.(string)
		if hasResource && !ok {
			return "Using"
		}
		var start int64
		if hasOffset {
			n, ok := offset.(json.Number)
			if !ok {
				return "Using"
			}
			var err error
			start, err = n.Int64()
			if err != nil || start < 0 {
				return "Using"
			}
		}
		if start > 0 || (path != "" && path != "SKILL.md") {
			return "Reading skill resource"
		}
		return "Using"
	}
	if run, ok := args["run"].(string); ok {
		if strings.HasPrefix(run, "mcp_") {
			return "Running MCP"
		}
		return "Running"
	}
	if _, ok := args["search"].(string); ok {
		return "Searching toolbox"
	}
	if _, ok := args["open"].(string); ok {
		return "Opening"
	}
	return "Using"
}

func subagentActionTitle(args map[string]any) string {
	if request, ok := args["request"]; ok {
		args, _ = cardObject(request)
	}
	action, _ := args["action"].(string)
	name, named := args["agent"].(string)
	target := model.SafeCallText(name, 64)
	switch action {
	case "wait":
		return "waited for subagents"
	case "status":
		if target == "" {
			target = "subagents"
		}
		return "checked " + target
	case "close":
		if !named {
			list, _ := args["agents"].([]any)
			var names []string
			for _, item := range list {
				n, ok := item.(string)
				if !ok || n == "" {
					return "Managing"
				}
				names = append(names, n)
			}
			if len(names) == 0 {
				return "Managing"
			}
			target = model.SafeCallText(strings.Join(names, ", "), 96)
		}
		return "closed " + target
	case "stop":
		if named {
			return "stopped " + target
		}
	case "message":
		message, ok := args["message"].(string)
		if named && ok {
			if len(message) > 16*1024 {
				message = message[:16*1024]
			}
			preview := strings.Join(strings.FieldsFunc(message, func(r rune) bool { return r == ' ' || (r >= '\t' && r <= '\r') }), " ")
			if preview != "" {
				return target + " · " + model.SafeCallText(preview, 120)
			}
			return target
		}
	}
	return "Managing"
}

func savedOutputTitle(args map[string]any) string {
	if args == nil {
		return "Working: read_tool_result"
	}
	if request, exists := args["request"]; exists {
		args, _ = cardObject(request)
	}
	if _, search := args["search"]; search {
		return "Searching earlier conversation"
	}
	handle, _ := args["handle"].(string)
	handle = strings.Trim(handle, " \t\r\n")
	if handle == "" {
		return "Reading saved output"
	}
	// fx preserves leading zeroes in the displayed ID.
	if len(handle) > 1 {
		kind := strings.ToUpper(handle[:1])
		if number, err := strconv.ParseUint(handle[1:], 10, strconv.IntSize); err == nil && number != 0 {
			switch kind {
			case "T":
				return "Opening earlier tool call T" + handle[1:]
			case "M":
				return "Opening earlier turn M" + handle[1:]
			case "L":
				return "Opening earlier compaction L" + handle[1:]
			}
		}
	}
	if strings.HasPrefix(handle, "image-result-") {
		return "Reloading saved images"
	}
	command := strings.HasPrefix(handle, "fx-command-replay-") && strings.HasSuffix(handle, ".bin")
	if query, _ := args["query"].(string); query != "" {
		noun := "saved"
		if command {
			noun = "command"
		}
		return "Searching " + noun + " output for \"" + model.SafeCallText(query, 60) + "\""
	}
	if command {
		return "Reading more command output"
	}
	return "Reading more output"
}

func searchAliasTitle(args map[string]any) string {
	query, ok := args["query"].(string)
	if !ok {
		query = "web"
	}
	title := "Searching " + clippedSearchLabel(query, 120, 160)
	for _, scope := range []string{"allowed", "blocked"} {
		domains, _ := args[scope+"_domains"].([]any)
		if len(domains) == 0 {
			continue
		}
		var shown []string
		for _, domain := range domains[:min(3, len(domains))] {
			name, ok := domain.(string)
			if !ok {
				name = "?"
			}
			shown = append(shown, clippedSearchLabel(name, 48, 64))
		}
		title += " | " + scope + ": " + strings.Join(shown, ", ")
		if len(domains) > 3 {
			title += " +" + strconv.Itoa(len(domains)-3)
		}
	}
	return title
}

// fx clips by display width into a fixed byte buffer before escaping terminal
// controls. A multibyte character can straddle the end of that buffer.
func clippedSearchLabel(text string, width, capacity int) string {
	if uniseg.StringWidth(text) > width {
		g := uniseg.NewGraphemes(text)
		used, end := 0, 0
		for g.Next() {
			used += g.Width()
			if used > width-3 {
				break
			}
			_, end = g.Positions()
		}
		text = text[:min(end, capacity)]
		if len(text)+3 <= capacity {
			text += "..."
		}
	}
	var suffix string
	for !utf8.ValidString(text) && len(text) > 0 {
		suffix = fmt.Sprintf("\\x%02x", text[len(text)-1]) + suffix
		text = text[:len(text)-1]
	}
	return model.SafeCallText(text, math.MaxInt) + suffix
}
