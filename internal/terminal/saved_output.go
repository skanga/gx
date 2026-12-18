package terminal

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"

	"gx/internal/model"
	"gx/internal/session"
	"gx/internal/workspace"
)

type savedOutputRow struct {
	handle, subject, source, query string
	search                         bool
}

func (t *Terminal) describeSavedOutput(c model.Call) savedOutputRow {
	row := savedOutputRow{subject: "more output"}
	req, err := workspace.ParseResultSelector(c)
	if err != nil {
		return row
	}
	if req.Phrases != nil {
		return savedOutputRow{subject: "earlier conversation", search: true}
	}
	row.handle = req.Handle
	if t.Agent != nil && t.Agent.Session != nil && row.handle != "" {
		call := t.Agent.Session.OutputSource(c.ID, row.handle)
		switch call.Name {
		case "read_file", "edit_file", "write_file":
			var args struct{ Path string }
			if json.Unmarshal([]byte(call.Arguments), &args) == nil && args.Path != "" {
				row.source = statusLine(filepath.Base(args.Path), 100)
			}
		case "shell":
			run := shellRunForDisplay(call.Arguments)
			if run.Action == "run" {
				row.source = foregroundName(run, t.group.shellName(run))
			}
		}
	}
	if req.Query != "" {
		row.search = true
		row.query = fmt.Sprintf("%q", statusLine(req.Query, 100))
		row.subject = "earlier output"
		if row.source != "" {
			row.subject = row.source + " output"
		}
	}
	return row
}

func (r savedOutputRow) label(active bool) string {
	verb := "Read"
	if active {
		verb = "Reading"
	}
	if r.search {
		verb = "Searched"
		if active {
			verb = "Searching"
		}
	}
	label := verb + " " + r.subject
	if r.query != "" {
		return label + " for " + r.query
	}
	if r.source != "" {
		return label + " from " + r.source
	}
	return label
}

func (g *toolGroup) addSavedOutput(r savedOutputRow, status, result string) {
	g.command = commandAttempts{}
	g.refused = refusedCommands{}
	g.lastKey, g.repeats = "", 0
	if status != "completed" {
		if reason, _, ok := strings.Cut(result, ": ResultHandleNotFound."); ok {
			result = reason + ": ResultHandleNotFound"
		}
		verb := ""
		if status == "error" || status == "failed" {
			verb = "Couldn't"
		}
		subject := "read more output"
		if r.search {
			subject = "search " + r.subject
		}
		g.rows = append(g.rows, g.failureLabel(status, subject, result, verb))
		return
	}
	g.endingFailures = 0
	if r.search {
		g.count("search").n++
		if r.query != "" && r.source != "" {
			g.explore(r.handle, "Searched "+r.subject+" for", r.query, r.query, "")
			return
		}
	} else {
		g.count("output read").n++
		if r.source != "" {
			g.explore("output read", "Read more output from", r.handle, r.source, "")
			return
		}
	}
	g.rows = append(g.rows, r.label(false))
}

// The full transcript keeps each search separate and names the original
// path or command, even when the compact view combines several searches.
func savedOutputDetail(c model.Call, earlier []session.Operation) string {
	req, err := workspace.ParseResultSelector(c)
	if err != nil || req.Handle == "" {
		return ""
	}
	op := session.FindOutputSource(earlier, req.Handle)
	var source string
	switch op.Call.Name {
	case "read_file", "edit_file", "write_file":
		source = op.Target
		if source == "" {
			var args struct{ Path string }
			if json.Unmarshal([]byte(op.Call.Arguments), &args) == nil {
				source = args.Path
			}
		}
	case "shell":
		run := shellRunForDisplay(op.Call.Arguments)
		if run.Action == "run" {
			source = model.RedactDiagnostic(run.Command)
		}
	}
	if source == "" {
		return ""
	}
	source = statusLine(source, 4096)
	if req.Query != "" {
		return fmt.Sprintf("Searched %s output for %q", source, statusLine(req.Query, 4096))
	}
	return "Read more output from " + source
}
