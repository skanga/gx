package terminal

import (
	"encoding/json"
	"path/filepath"
	"strings"

	"gx/internal/model"
)

// Decode complete top-level scalar fields even if the next field is unfinished.
// Only the toolbox's arguments object can provide a nested tool's target.
func previewFields(d *json.Decoder, target map[string]json.RawMessage, nested map[string]json.RawMessage) {
	if tok, err := d.Token(); err != nil || tok != json.Delim('{') {
		return
	}
	for d.More() {
		tok, err := d.Token()
		key, ok := tok.(string)
		if err != nil || !ok {
			return
		}
		if key == "arguments" && nested != nil {
			previewFields(d, nested, nil)
			continue
		}
		var value json.RawMessage
		if d.Decode(&value) != nil {
			return
		}
		switch key {
		case "url", "query", "path", "pattern", "run", "include_domains", "allowed_domains":
			target[key] = value
		}
	}
	_, _ = d.Token()
}

func streamingToolLabel(name, prefix string) string {
	switch name {
	case "toolbox", "web_fetch", "web_search", "exa_search", "parallel_search", "perplexity_search", "read_file", "grep_files", "glob_files":
	default:
		return ""
	}
	fields, nested := map[string]json.RawMessage{}, map[string]json.RawMessage{}
	field := func(key string) string { var text string; _ = json.Unmarshal(fields[key], &text); return text }
	previewFields(json.NewDecoder(strings.NewReader(prefix)), fields, nested)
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
