package session

import (
	"encoding/json"
	"strings"
)

type OpenedRecord struct{ Kind, Target string }

// ArchiveRecordID normalizes a turn, tool-call or compaction handle for display and lookup.
func ArchiveRecordID(handle string) string {
	id := strings.ToUpper(strings.TrimSpace(handle))
	if !validFXRecordID(id) {
		return ""
	}
	return id
}

func validOpenedKind(kind string) bool {
	switch kind {
	case "read", "search", "run", "fetch", "edit", "write", "mcp":
		return true
	}
	return false
}

// DescribeOpenedRecord reads the original arguments from a saved tool-call
// record, before byte-range or query selection removes its header.
func DescribeOpenedRecord(handle, text string) *OpenedRecord {
	id := ArchiveRecordID(handle)
	if id == "" || id[0] != 'T' {
		return nil
	}
	title, rest, ok := strings.Cut(text, "\n")
	if !ok || !strings.HasPrefix(title, id+" ") {
		return nil
	}
	tool, _, _ := strings.Cut(strings.TrimPrefix(title, id+" "), ": ")
	_, rest, ok = strings.Cut(rest, "\n\nArguments:\n")
	if !ok {
		return nil
	}
	raw, _, ok := strings.Cut(rest, "\n\nResult:\n")
	if !ok {
		return nil
	}
	var args map[string]json.RawMessage
	if json.Unmarshal([]byte(raw), &args) != nil {
		return nil
	}
	if nested := args["request"]; nested != nil {
		var encoded string
		if json.Unmarshal(nested, &encoded) == nil {
			nested = json.RawMessage(encoded)
		}
		args = nil
		if json.Unmarshal(nested, &args) != nil {
			return nil
		}
	}
	if tool == "toolbox" {
		inner := args["arguments"]
		if json.Unmarshal(args["run"], &tool) != nil {
			return nil
		}
		args = nil
		if !strings.HasPrefix(tool, "mcp_") && json.Unmarshal(inner, &args) != nil {
			return nil
		}
	}
	var kind, field, target string
	switch tool {
	case "read_file":
		kind, field = "read", "path"
	case "edit_file":
		kind, field = "edit", "path"
	case "write_file":
		kind, field = "write", "path"
	case "grep_files", "glob_files":
		kind, field = "search", "pattern"
	case "web_search", "exa_search", "perplexity_search", "parallel_search", "web_search_preview", "google_search":
		kind, field = "search", "query"
	case "shell":
		kind, field = "run", "command"
	case "web_fetch":
		kind, field = "fetch", "url"
	default:
		if !strings.HasPrefix(tool, "mcp_") {
			return nil
		}
		kind, target = "mcp", tool
	}
	if field != "" && json.Unmarshal(args[field], &target) != nil {
		return nil
	}
	target = strings.Trim(target, " \t\r\n")
	if len(target) == 0 || len(target) > 1024 {
		return nil
	}
	return &OpenedRecord{Kind: kind, Target: target}
}

func (s *Session) OpenedToolRecord(callID string) *OpenedRecord {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := len(s.state.Operations) - 1; i >= 0; i-- {
		op := s.state.Operations[i]
		if op.Call.ID == callID {
			if op.OpenedRecord == nil {
				return nil
			}
			r := *op.OpenedRecord
			return &r
		}
	}
	return nil
}
