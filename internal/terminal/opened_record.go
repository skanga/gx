package terminal

import (
	"encoding/json"
	"fmt"
	"path"
	"strconv"
	"strings"

	"gx/internal/model"
	"gx/internal/session"
	"gx/internal/workspace"
)

func reopenedID(c model.Call) string {
	if c.Name != "read_tool_result" {
		return ""
	}
	var args struct {
		Handle          string
		Request, Search json.RawMessage
	}
	if json.Unmarshal([]byte(c.Arguments), &args) != nil {
		return ""
	}
	if nested := args.Request; nested != nil {
		var text string
		if json.Unmarshal(nested, &text) == nil {
			nested = json.RawMessage(text)
		}
		args.Handle, args.Search = "", nil
		if json.Unmarshal(nested, &args) != nil {
			return ""
		}
	}
	if args.Search != nil {
		return ""
	}
	return session.ArchiveRecordID(args.Handle)
}

// ReopenedGroupRow describes consecutive reads as one terminal row.
func ReopenedGroupRow(count int, running bool) string {
	if running {
		return fmt.Sprintf("Re-reading %d earlier results", count)
	}
	return fmt.Sprintf("Re-read %d earlier results from before compaction", count)
}

// ReopenedRow describes one archive read using the saved call when available.
func ReopenedRow(id, status string, record *session.OpenedRecord) string {
	if id == "" {
		return ""
	}
	noun := "an earlier tool call"
	switch id[0] {
	case 'M':
		noun = "an earlier turn"
	case 'L':
		noun = "an earlier summary"
	}
	switch status {
	case "started":
		return "Reopening " + noun
	case "error", "failure", "failed", "invalid":
		return "Couldn't reopen " + noun
	case "cancelled":
		return "Cancelled reopening " + noun
	case "completed":
	default:
		return ""
	}
	if id[0] == 'T' && record != nil {
		target := record.Target
		switch record.Kind {
		case "read", "edit", "write":
			if strings.TrimRight(target, "/") != "" {
				noun = "earlier " + record.Kind + " of " + path.Base(target)
			}
		case "search":
			noun = "earlier search for " + strconv.Quote(target)
		case "run":
			noun = "earlier run of " + shellSteps(target)
		case "fetch":
			host, page := fetchTarget(target)
			noun = "earlier fetch of " + host
			if host == "" {
				noun = "earlier fetch of " + page
			}
			if host != "" && page != "" {
				noun = "earlier fetch of " + path.Base(page) + " · " + host
			}
		case "mcp":
			noun = "earlier use of " + workspace.MCPSubject(model.Call{Name: target}, "")
		}
	}
	return "Reopened " + statusLine(noun, 4096)
}
