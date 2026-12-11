package terminal

import (
	"encoding/json"
	"path/filepath"

	"gx/internal/model"
)

func streamingToolLabel(name, prefix string) string {
	switch name {
	case "vision":
		return "Inspecting images"
	case "toolbox", "web_fetch", "web_search", "exa_search", "parallel_search", "perplexity_search", "read_file", "grep_files", "glob_files":
	default:
		return ""
	}
	fields, nested := model.StreamedToolFields(prefix, "arguments")
	field := func(key string) string { var text string; _ = json.Unmarshal(fields[key], &text); return text }
	if name == "toolbox" {
		name, fields = field("run"), nested
	}
	switch name {
	case "web_fetch":
		if field("url") != "" {
			raw, _ := json.Marshal(fields)
			host, path := fetchPage(string(raw))
			return fetchRow(host, path, "started")
		}
	case "web_search", "exa_search", "parallel_search", "perplexity_search":
		if field("query") != "" {
			raw, _ := json.Marshal(fields)
			hostedName := name
			if name == "web_search" {
				hostedName = ""
			}
			_, label := webSearchLabel(model.Call{Arguments: string(raw), HostedName: hostedName}, "started")
			return label
		}
	case "read_file":
		if path := field("path"); path != "" {
			return "Reading " + statusLine(filepath.Base(path), 100)
		}
	case "grep_files", "glob_files":
		if pattern := field("pattern"); pattern != "" {
			verb := "Searching "
			if name == "glob_files" {
				verb = "Matching "
			}
			return verb + statusLine(pattern, 100)
		}
	}
	return ""
}

func (t *Terminal) previewTool(name, prefix string) bool {
	label := streamingToolLabel(name, prefix)
	if name != "" && label == "" {
		return false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.progress.preview = label
	t.paintTurnProgressLocked()
	return label != ""
}
