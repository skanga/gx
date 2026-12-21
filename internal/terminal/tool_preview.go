package terminal

import (
	"encoding/json"
	"fmt"
	"math"
	"path/filepath"
	"slices"
	"strings"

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
		if field("run") == "" {
			if query := strings.TrimSpace(field("search")); query != "" {
				return "Searching toolbox " + model.SafeCallText(query, 100)
			}
			if open := field("open"); open != "" {
				if strings.HasPrefix(open, "skill:") {
					if resource := field("resource"); resource != "" && resource != "SKILL.md" {
						return "Reading skill resource " + model.SafeCallText(resource, 100)
					}
					open = filepath.Base(open)
				}
				return "Opening " + model.SafeCallText(open, 100)
			}
			return ""
		}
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
			var start, count int64
			_ = json.Unmarshal(fields["start_line"], &start)
			_ = json.Unmarshal(fields["line_count"], &count)
			return "Reading " + model.SafeCallText(filepath.Base(path), 100) + readLineSuffix(start, count)
		}
	case "grep_files", "glob_files":
		if pattern := field("pattern"); pattern != "" {
			verb := "Searching "
			if name == "glob_files" {
				verb = "Matching "
			}
			return verb + model.SafeCallText(pattern, 100)
		}
	}
	return ""
}

func (t *Terminal) previewTool(name, prefix string) bool {
	label := streamingToolLabel(name, prefix)
	var handle string
	t.mu.Lock()
	defer t.mu.Unlock()
	if name == "read_tool_result" {
		// Wait for the full selector so a handle arriving before a query
		// does not turn the search into a range read.
		if !json.Valid([]byte(prefix)) {
			return false
		}
		call := model.Call{Name: name, Arguments: prefix}
		if id := reopenedID(call); id != "" {
			label = ReopenedRow(id, "started", nil)
		} else if _, query := t.savedWebQuery(call); query != "" {
			label = "Searching web results for " + query
		} else {
			row := t.describeSavedOutput(call)
			if row.query != "" && row.source != "" {
				handle = row.handle
				t.progress.previewSubject = row.subject
				if handle != t.progress.previewHandle {
					t.progress.previewQueries = nil
				}
				if !slices.Contains(t.progress.previewQueries, row.query) {
					t.progress.previewQueries = append(t.progress.previewQueries, row.query)
				}
				row.query = strings.Join(t.progress.previewQueries, ", ")
			}
			label = row.label(true)
		}
	}
	if name != "" && label == "" {
		return false
	}
	t.progress.previewHandle = handle
	if handle == "" {
		t.progress.previewSubject = ""
		t.progress.previewQueries = nil
	}
	t.progress.preview = label
	t.paintTurnProgressLocked()
	return label != ""
}

type readDisplayArgs struct {
	Path  string
	Start int64 `json:"start_line"`
	Count int64 `json:"line_count"`
}

func readLineSuffix(start, count int64) string {
	if count <= 0 {
		if start <= 1 {
			return ""
		}
		return fmt.Sprintf(" L%d+", start)
	}
	start = max(1, start)
	end := start + min(count-1, math.MaxInt64-start)
	return fmt.Sprintf(" L%d-%d", start, end)
}
