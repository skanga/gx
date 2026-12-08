package terminal

import (
	"encoding/json"
	"path"
	"strconv"
	"strings"
	"unicode"

	"gx/internal/model"
	"gx/internal/session"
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

func reopenedRow(id, status string, record *session.OpenedRecord) string {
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
	case "error", "failure", "invalid":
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
			noun = "earlier use of " + reopenedMCPName(target)
		}
	}
	return "Reopened " + statusLine(noun, 4096)
}

// Without a saved server identity, multiple separators or a truncated alias
// make the tool name ambiguous. fx uses a generic label in both cases.
func reopenedMCPName(alias string) string {
	rest, ok := strings.CutPrefix(alias, "mcp_")
	server, tool, split := strings.Cut(rest, "_")
	if !ok || !split || server == "" || tool == "" || strings.Contains(tool, "_") || len(alias) >= 64 {
		return "an MCP tool"
	}
	var words strings.Builder
	runes := []rune(tool)
	for i, r := range runes {
		if i > 0 && unicode.IsUpper(r) && (unicode.IsLower(runes[i-1]) || unicode.IsDigit(runes[i-1]) || i+1 < len(runes) && unicode.IsLower(runes[i+1]) && unicode.IsUpper(runes[i-1])) {
			words.WriteByte(' ')
		}
		words.WriteRune(unicode.ToLower(r))
	}
	name := []rune(server)
	name[0] = unicode.ToUpper(name[0])
	return string(name) + " to " + words.String()
}
