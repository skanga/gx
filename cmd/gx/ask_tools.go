package main

import (
	"cmp"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"gx/internal/model"
	"gx/internal/permissions"
	"gx/internal/session"
	"gx/internal/terminal"
	"gx/internal/workspace"

	"github.com/charmbracelet/x/term"
	"github.com/rivo/uniseg"
)

func askToolRecord(op session.Operation) askCall {
	call := workspace.CarriedTool(op.Call)
	record := askCall{Name: call.Name, Status: "error", CommandResult: op.CommandResult}
	if op.Status == "completed" {
		record.Status = "success"
	}
	switch call.Name {
	case "ask_user_question":
		record.Question = firstAskQuestion(call.Arguments)
	case "shell":
		if record.Status == "error" {
			run, _ := workspace.ParseShellRun(call.Arguments)
			switch run.Action {
			case "run", "interact", "stop":
				record.Action = run.Action
			}
			record.Error = askShellFailure(op)
		}
	}
	return record
}

func firstAskQuestion(arguments string) string {
	var args struct{ Questions json.RawMessage }
	if json.Unmarshal([]byte(arguments), &args) != nil {
		return ""
	}
	raw := args.Questions
	if len(raw) > 0 && raw[0] == '"' {
		var encoded string
		if json.Unmarshal(raw, &encoded) != nil {
			return ""
		}
		raw = []byte(encoded)
	}
	var batch []json.RawMessage
	var first struct{ Question string }
	if json.Unmarshal(raw, &batch) != nil || len(batch) == 0 || json.Unmarshal(batch[0], &first) != nil {
		return ""
	}
	return askTextPrefix(strings.Trim(first.Question, " \t\r\n"), 256)
}

var askShellErrorCode = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

func askShellFailure(op session.Operation) *askShellError {
	if op.Status == "denied" {
		return &askShellError{"rejected", "rejected"}
	}
	if c := op.CommandResult; c != nil {
		code := "command_failed"
		switch {
		case c.Indeterminate:
			code = "termination_indeterminate"
		case c.OutputIncomplete:
			code = "output_incomplete"
		case c.TimedOut:
			code = "timeout"
		case c.Signal != nil:
			code = "signal"
		case c.ExitCode != nil && *c.ExitCode != 0:
			code = "nonzero_exit"
		}
		return &askShellError{"command_failed", code}
	}
	var body struct{ Error struct{ Tool, Code string } }
	code := "tool_failed"
	if json.Unmarshal([]byte(op.Result), &body) == nil && body.Error.Tool == "shell" && askShellErrorCode.MatchString(body.Error.Code) {
		code = body.Error.Code
	}
	return &askShellError{"tool_failed", code}
}

// Rows are grouped only until the next assistant text or approval prompt.
type askToolRow struct {
	key, kind, label, status, source string
	count, writes, added, removed    int
}
type askToolGroup struct{ calls []askToolRow }

// Retain individual outcomes: a failed repeat must not overwrite the prior
// successful call. Aggregate only for display.
func (g *askToolGroup) rows() []askToolRow {
	var rows []askToolRow
	keys := make(map[string][]string)
	names := make(map[[2]string]string)
	for index, call := range g.calls {
		if call.kind == "archive" {
			if index > 0 && g.calls[index-1].kind == "archive" && g.calls[index-1].status == "completed" && (call.status == "started" || call.status == "completed") {
				row := &rows[len(rows)-1]
				row.count++
				row.status = call.status
				row.label = terminal.ReopenedGroupRow(row.count, call.status == "started")
			} else {
				rows = append(rows, call)
			}
			continue
		}
		merged := false
		for i, r := range rows {
			if r.kind != call.kind || r.status != "completed" || (call.status != "completed" && call.status != "started") {
				continue
			}
			if r.key != call.key && r.kind != "read" && !(r.kind == "output read" && r.source != "" && call.source != "") {
				continue
			}
			if r.kind == "edit" && call.status == "started" {
				// Keep the last committed counts while the next edit is running.
				merged = true
				break
			}
			rows[i].count++
			rows[i].writes += call.writes
			rows[i].added += call.added
			rows[i].removed += call.removed
			rows[i].label, rows[i].status = call.label, call.status
			merged = true
			break
		}
		if !merged {
			rows = append(rows, call)
		}
		if call.status != "started" && call.status != "completed" {
			continue
		}
		source := call.source
		if call.kind == "read" {
			source = filepath.Base(call.key)
		}
		if source != "" {
			ordered := keys[call.kind]
			if i := slices.Index(ordered, call.key); i >= 0 {
				ordered = slices.Delete(ordered, i, i+1)
			}
			keys[call.kind] = append(ordered, call.key)
			names[[2]string{call.kind, call.key}] = source
		}
	}
	for i, row := range rows {
		ordered := keys[row.kind]
		if len(ordered) < 2 || (row.status != "started" && row.status != "completed") {
			continue
		}
		prefix := "Reading "
		if row.kind == "output read" {
			if row.source == "" {
				continue
			}
			prefix = "Read more output from "
			if row.status == "started" {
				prefix = "Reading more output from "
			}
		}
		labels := make([]string, 0, len(ordered))
		for _, key := range ordered {
			labels = append(labels, names[[2]string{row.kind, key}])
		}
		rows[i].label = prefix + strings.Join(labels, ", ")
		rows[i].count = 1
	}
	return rows
}

const (
	askAddedStyle   = "\x1b[38;2;48;164;108m"
	askRemovedStyle = "\x1b[38;2;229;72;77m"
	askResetStyle   = "\x1b[0m"
)

var askPlainText = strings.NewReplacer(askAddedStyle, "", askRemovedStyle, "", askResetStyle, "")

func editCounts(added, removed int, separator string, color bool) string {
	var parts []string
	if added > 0 {
		n := fmt.Sprintf("+%d", added)
		if color {
			n = askAddedStyle + n + askResetStyle
		}
		parts = append(parts, n)
	}
	if removed > 0 {
		n := fmt.Sprintf("-%d", removed)
		if color {
			n = askRemovedStyle + n + askResetStyle
		}
		parts = append(parts, n)
	}
	return strings.Join(parts, separator)
}

func (r askToolRow) text(width int, color bool) string {
	suffix := ""
	unit := "calls"
	if r.kind == "edit" {
		if counts := editCounts(r.added, r.removed, "/", color); counts != "" {
			suffix = " " + counts
		}
		switch r.writes {
		case 0:
			unit = "edits"
		case r.count:
			unit = "writes"
		default:
			unit = "changes"
		}
	}
	if r.count > 1 && r.kind != "archive" {
		if r.kind == "mcp" {
			suffix = fmt.Sprintf(" ×%d", r.count)
		} else {
			suffix += fmt.Sprintf(" · %d %s", r.count, unit)
		}
	}
	if suffix != "" {
		room := width - uniseg.StringWidth(askPlainText.Replace(suffix))
		if room > 0 {
			return clipToolText(r.label, room) + suffix
		}
		// On a very narrow terminal show as much of the count as will fit.
		return clipToolText(strings.TrimSpace(askPlainText.Replace(suffix)), width)
	}
	return clipToolText(r.label, width)
}

func (g *askToolGroup) text(width int, collapsed, color bool) string {
	rows := g.rows()
	if len(rows) == 0 {
		return ""
	}
	if len(rows) == 1 {
		return "● " + rows[0].text(width-2, color)
	}
	var added, removed int
	// The initial order breaks ties between kinds of work, as in fx.
	kinds := []string{"edit", "command", "session", "mcp", "tool open", "skill open", "toolbox search", "read", "output read", "search", "other"}
	counts := map[string]int{}
	seen := map[[2]string]bool{}
	var writes, changes, runningChanges, runningCommands int
	var denied, cancelled, commandFailures, otherFailures, endingFailures int
	commandMark := ""
	for _, r := range g.calls {
		switch r.status {
		case "denied":
			denied++
			continue
		case "cancelled", "interrupted":
			cancelled++
			continue
		case "completed", "started":
			endingFailures = 0
		default:
			if r.kind != "command" {
				otherFailures++
				endingFailures++
				continue
			}
			commandFailures++
			endingFailures = 0
		}
		id := [2]string{r.kind, r.key}
		switch r.kind {
		case "archive":
			counts["search"]++
		case "edit", "read", "search", "session":
			if r.key == "" || !seen[id] {
				counts[r.kind]++
				seen[id] = true
			}
		default:
			counts[r.kind]++
		}
		if r.kind == "edit" {
			changes++
			writes += r.writes
			if r.status == "started" {
				runningChanges++
			}
		}
		added += r.added
		removed += r.removed
		if r.kind == "command" {
			switch r.status {
			case "completed":
				commandMark = " ✓"
			case "error":
				commandMark = " ✗"
			case "started":
				runningCommands++
			}
		}
	}
	if counts["command"] > 0 {
		counts["session"] = 0
	}
	slices.SortStableFunc(kinds[1:], func(a, b string) int {
		return cmp.Compare(counts[b], counts[a])
	})
	var names []string
	commandIndex := -1
	for _, kind := range kinds {
		if counts[kind] == 0 {
			continue
		}
		if len(names) == 3 {
			names = append(names, "and more")
			break
		}
		verb, noun := "", ""
		switch kind {
		case "command":
			verb, noun = "ran", "command"
			if runningCommands == counts[kind] {
				verb = "running"
			}
		case "session":
			verb, noun = "checked", "shell session"
		case "read":
			verb, noun = "read", "file"
		case "toolbox search":
			verb = "searched the toolbox"
		case "tool open":
			verb, noun = "opened", "tool"
		case "skill open":
			verb, noun = "opened", "skill"
		case "mcp":
			if counts[kind] == 1 {
				verb = "used an MCP tool"
			} else {
				verb = "used MCP tools"
			}
		case "output read":
			verb = "read more output"
		case "search":
			verb = "searched"
		case "edit":
			verb, noun = "edited", "file"
			switch {
			case writes == changes && runningChanges > 0:
				verb = "writing"
			case writes == changes:
				verb = "wrote"
			case runningChanges > 0:
				verb = "editing"
			}
		default:
			verb, noun = "used", "tool"
		}
		name := verb
		if noun != "" {
			if counts[kind] == 1 {
				name += " a " + noun
			} else {
				name += " " + noun + "s"
			}
		}
		if kind == "edit" && collapsed {
			if n := editCounts(added, removed, " ", color); n != "" {
				name += " " + n
			}
		}
		if kind == "command" {
			commandIndex = len(names)
		}
		names = append(names, name)
	}
	var outcomes []string
	if len(names) == 0 && otherFailures > 0 {
		label := "calls failed"
		if otherFailures == 1 {
			label = "call failed"
		}
		names = append(names, fmt.Sprintf("%d %s", otherFailures, label))
		endingFailures = 0
	}
	failed := commandFailures
	if collapsed {
		failed += endingFailures
	}
	if failed > 0 && !(failed == 1 && commandMark == " ✗" && commandIndex >= 0) {
		outcomes = append(outcomes, fmt.Sprintf("%d failed", failed))
	}
	if denied > 0 {
		outcomes = append(outcomes, fmt.Sprintf("%d denied", denied))
	}
	if cancelled > 0 {
		outcomes = append(outcomes, fmt.Sprintf("%d cancelled", cancelled))
	}
	if len(names) == 0 {
		names, outcomes = outcomes[:1], outcomes[1:]
	}
	states := ""
	if len(outcomes) > 0 {
		states = " · " + strings.Join(outcomes, " · ")
	}
	if commandMark == " ✓" && runningCommands > 0 {
		commandMark = ""
	}
	names[0] = "● " + strings.ToUpper(names[0][:1]) + names[0][1:]
	var out strings.Builder
	for kept := len(names); kept > 0; kept-- {
		header := strings.Join(names[:kept], ", ")
		if kept < len(names) {
			header += " …"
		}
		tail := states
		if commandIndex >= 0 && commandIndex < kept {
			tail = commandMark + states
		}
		if uniseg.StringWidth(askPlainText.Replace(header+tail)) <= width {
			out.WriteString(header + tail)
			break
		}
		if kept == 1 {
			tailWidth := uniseg.StringWidth(tail)
			if 2*tailWidth <= width {
				out.WriteString(clipToolText(askPlainText.Replace(names[0]), width-tailWidth) + tail)
			} else {
				out.WriteString(clipToolText(askPlainText.Replace(names[0])+tail, width))
			}
		}
	}
	for i, r := range rows {
		if i == len(rows)-1 {
			out.WriteString("\n└ ")
		} else {
			out.WriteString("\n├ ")
		}
		out.WriteString(r.text(width-2, color))
	}
	return out.String()
}

// Store only the display name. A recalled result may contain arbitrary output.
func (t *askTerminal) rememberOutput(handle, source string) {
	if handle == "" || source == "" {
		return
	}
	if t.outputSources == nil {
		t.outputSources = make(map[string]string)
	}
	t.outputSources[handle] = source
}

// Rebuild the display index in operation order so repeated handles have the
// same source after a restart as they had in the originating terminal.
func (t *askTerminal) restoreOutputSources(ops []session.Operation) {
	for _, op := range ops {
		if op.Status != "completed" {
			continue
		}
		switch op.Call.Name {
		case "read_file":
			var args struct{ Path string }
			_ = json.Unmarshal([]byte(op.Call.Arguments), &args)
			path := args.Path
			if path == "" {
				path = op.Target
			}
			if path != "" {
				t.rememberOutput(session.ResultHandle(op.Result), printableSetting(filepath.Base(path)))
			}
		case "shell":
			t.rememberShellOutput(op.Call, op.Result)
		}
	}
}

type askShellResult struct {
	State      string
	FullOutput string `json:"full_output_handle"`
	Output     *string
	Truncated  bool
	SessionID  string `json:"session_id"`
	ExitCode   int    `json:"exit_code"`
}

func (t *askTerminal) rememberShellOutput(call model.Call, result string) (shell askShellResult, ok bool) {
	sh, err := workspace.ParseShellRun(call.Arguments)
	if err != nil || json.Unmarshal([]byte(result), &shell) != nil {
		return shell, false
	}
	source := t.programs[sh.SessionID]
	if sh.Action == "run" {
		source = strings.TrimPrefix(askToolLabel("shell", sh.Command), "Running ")
		if shell.SessionID != "" {
			if t.programs == nil {
				t.programs = make(map[string]string)
			}
			t.programs[shell.SessionID] = source
		}
	}
	t.rememberOutput(shell.FullOutput, source)
	if shell.Output != nil && !shell.Truncated {
		t.rememberOutput(session.ShellOutputHandle(*shell.Output), source)
	} else if shell.Truncated && shell.FullOutput == "" {
		t.rememberOutput(session.ResultHandle(result), source)
	}
	return shell, true
}

func (t *askTerminal) tool(call model.Call, target, status, result string, edit *session.EditSummary) {
	label := askToolLabel(call.Name, target)
	kind, key := "other", call.Name+":"+label

	switch call.Name {
	case "vision":
		if status == "completed" {
			label = "Inspected images"
		}
	case "web_search":
		label = "Searching web"
		if status == "completed" {
			label = "Searched web"
		}
	case "shell":
		sh, _ := workspace.ParseShellRun(call.Arguments)
		kind = "command"
		if sh.Action == "run" {
			label = askToolLabel("shell", sh.Command)
			key = label
		}
		if sh.Action == "interact" || sh.Action == "stop" {
			kind, key = "session", sh.SessionID
			program := t.programs[sh.SessionID]
			if program == "" {
				program = "shell session"
			}
			label = "Checking " + program
			if sh.Action == "stop" {
				label = "Stopping " + program
			}
		}
	case "read_tool_result":
		if args, err := workspace.ParseResultSelector(call); err == nil {
			if id := session.ArchiveRecordID(args.Handle); id != "" {
				var record *session.OpenedRecord
				if status == "completed" && t.session != nil {
					record = t.session.OpenedToolRecord(call.ID)
				}
				if row := terminal.ReopenedRow(id, status, record); row != "" {
					kind, key, label = "archive", id, row
					break
				}
			}
			key = args.Handle
			if args.Query != "" || args.Search != nil {
				kind, key = "search", call.Name+":"+call.Arguments
				verb := "Searched"
				if status == "started" {
					verb = "Searching"
				}
				label = verb + " earlier conversation"
				if args.Query != "" {
					label = verb + " earlier output"
					if source := t.outputSources[strings.TrimSpace(args.Handle)]; source != "" {
						label = verb + " " + source + " output"
					}
				}
				if args.Query != "" {
					label += " for " + fmt.Sprintf("%q", printableSetting(args.Query))
				}
			} else {
				kind, label = "output read", "Read more output"
				if status == "started" {
					label = "Reading more output"
				}
				if source := t.outputSources[key]; source != "" {
					label += " from " + source
				}
			}
		}
	case "read_file":
		kind, key = "read", printableSetting(target)
		if status == "completed" && key != "" {
			t.rememberOutput(session.ResultHandle(result), filepath.Base(key))
		}
	case "search", "grep_files", "glob_files", "list_files":
		kind = "search"
	case "write_file", "edit_file":
		kind, key = "edit", filepath.Clean(target)
		if edit != nil {
			key = edit.Path
			verb := "Edited"
			if call.Name == "write_file" {
				verb = "Wrote"
			}
			label = verb + " " + printableSetting(filepath.Base(edit.Path))
		}
	default:
		if activity, ok := workspace.DescribeToolboxActivity(call, status, result); ok {
			kind, key = activity.Kind, activity.Key
			label = strings.TrimSpace(activity.Verb + " " + printableSetting(activity.Subject))
		}
	}
	if status == "completed" && call.Name == "shell" {
		if shell, ok := t.rememberShellOutput(call, result); ok && kind == "command" {
			if shell.State == "running" && shell.SessionID != "" {
				key = shell.SessionID
				label = "Still running: " + label
			} else if shell.ExitCode != 0 {
				status = "error"
				label = fmt.Sprintf("Failed: %s: exit %d", label, shell.ExitCode)
			}
		}
	} else if status != "started" && status != "completed" && kind != "archive" {
		actionLabel := label
		label = "Failed: " + label
		if status == "denied" || status == "cancelled" || status == "interrupted" {
			verb := "Cancelled"
			if status == "denied" {
				verb = "Denied"
			}
			label = verb + ": " + actionLabel
			if activity, ok := workspace.DescribeToolboxActivity(call, status, result); ok {
				if activity.Kind == "mcp" {
					verb = activity.Verb
				}
				label = strings.TrimSpace(verb + " " + printableSetting(activity.Subject))
			}
			if status == "denied" {
				if reason := permissions.DenialSummary(result); reason != "" {
					label += " · " + printableSetting(reason)
				}
			}
		} else if kind == "mcp" {
			label = actionLabel
		} else if kind == "output read" {
			label = "Couldn't read more output"
		} else if call.Name == "read_file" || call.Name == "glob_files" || call.Name == "grep_files" {
			label += ": " + printableSetting(workspace.FileFailureSummary(call.Name, result, target))
		} else {
			label += " · " + printableSetting(status)
		}
	}
	// An outside approval prompt has already committed the starting row.
	if status == "completed" && edit == nil && len(t.group.calls) == 0 {
		return
	}
	if status == "started" || len(t.group.calls) == 0 {
		t.finishRequest()
		t.group.calls = append(t.group.calls, askToolRow{kind: kind, count: 1})
	}
	row := &t.group.calls[len(t.group.calls)-1]
	row.kind, row.key, row.label, row.status = kind, key, label, status
	if kind == "output read" {
		row.source = t.outputSources[key]
	}
	if edit != nil {
		row.added, row.removed = edit.Added, edit.Removed
	}
	if call.Name == "write_file" {
		row.writes = 1
	}
	width, height := 80, 24
	if file, ok := t.out.(*os.File); ok {
		if w, h, err := term.GetSize(file.Fd()); err == nil && w > 0 && h > 0 {
			width, height = w, h
		}
	}
	limit := max(1, height-1)
	t.paintTools(fitAskToolGroup(t.group.text(width, limit == 1, t.color), width, limit))
}

// Keep a row available for Thinking. When a large group fills the screen,
// keep its header and newest calls in the portion we can still repaint.
func fitAskToolGroup(text string, width, limit int) string {
	lines := strings.Split(text, "\n")
	if len(lines) > limit {
		tail := lines[len(lines)-limit+1:]
		lines = append(lines[:1], tail...)
		if limit > 2 {
			lines[1] = "├ …"
		}
	}
	for i, line := range lines {
		plain := askPlainText.Replace(line)
		if uniseg.StringWidth(plain) > width {
			lines[i] = clipToolText(plain, width)
		}
	}
	return strings.Join(lines, "\n")
}

func clipToolText(line string, width int) string {
	if width <= 0 {
		return ""
	}
	if uniseg.StringWidth(line) <= width {
		return line
	}
	g := uniseg.NewGraphemes(line)
	cols, end := 0, 0
	for g.Next() {
		cols += g.Width()
		if cols >= width {
			break
		}
		_, end = g.Positions()
	}
	return line[:end] + "…"
}

func (t *askTerminal) paintTools(text string) {
	if strings.HasPrefix(text, t.painted) {
		fmt.Fprint(t.out, text[len(t.painted):])
	} else if os.Getenv("TERM") == "dumb" {
		fmt.Fprint(t.out, "\n", text)
	} else {
		// Replace the changed suffix. Already committed transcript rows above
		// the group remain in native scrollback.
		oldLines, newLines := strings.Split(t.painted, "\n"), strings.Split(text, "\n")
		common := 0
		for common < min(len(oldLines), len(newLines))-1 && oldLines[common] == newLines[common] {
			common++
		}
		rows := 0
		w := t.columns()
		for _, line := range oldLines[common:] {
			cells := uniseg.NewGraphemes(askPlainText.Replace(line))
			col := 0
			rows++
			for cells.Next() {
				n := cells.Width()
				if col+n > w {
					rows++
					col = 0
				}
				col += n
			}
		}
		if rows > 1 {
			fmt.Fprintf(t.out, "\x1b[%dA", rows-1)
		}
		fmt.Fprint(t.out, "\r\x1b[J", strings.Join(newLines[common:], "\n"))
	}
	t.painted = text
}

const askEventTargetBytes = 120

type askToolTargetArgs struct {
	Path, Command, Query, Pattern, URL, Source, Action string
	SessionID                                          string `json:"session_id"`
}

func (args askToolTargetArgs) eventTarget(w *workspace.Workspace, owner string, call model.Call) string {
	switch call.Name {
	case "read_file", "write_file", "edit_file", "list_files":
		return w.DisplayPath(args.Path)
	case "grep_files", "glob_files":
		return args.Pattern
	case "web_fetch":
		return args.URL
	case "install_skill":
		return args.Source
	case "web_search":
		return askWebSearchTarget(call.Arguments)
	case "subagent":
		return askSubagentTarget(call.Arguments)
	case "toolbox":
		return askToolboxTarget(call.Arguments)
	case "monitor":
		switch args.Action {
		case "start":
			return askCommandTarget(args.Command, w.Root)
		case "stop":
			if args.SessionID != "" {
				return "session " + args.SessionID
			}
			return ""
		}
		return args.Action
	case "shell":
		switch args.Action {
		case "run":
			return askCommandTarget(args.Command, w.Root)
		case "interact", "stop":
			if args.SessionID == "" {
				return ""
			}
			if command := w.ShellLaunchCommand(args.SessionID, owner); command != "" {
				return askCommandTarget(command, w.Root)
			}
			return "session " + args.SessionID
		}
		return args.Action
	case "search":
		return args.Query
	}
	return ""
}

func askToolboxTarget(raw string) string {
	var args struct {
		Run, Open, Search, Server *string
		Resource                  json.RawMessage
		Offset                    json.RawMessage
	}
	_ = json.Unmarshal([]byte(raw), &args)
	if args.Open != nil && (args.Resource != nil || args.Offset != nil) {
		var resource string
		var offset uint64
		if args.Offset != nil && json.Unmarshal(args.Offset, &offset) != nil {
			return ""
		}
		if json.Unmarshal(args.Resource, &resource) == nil && resource != "SKILL.md" {
			return resource
		}
		return ""
	}
	switch {
	case args.Run != nil:
		return *args.Run
	case args.Search != nil:
		if strings.Trim(*args.Search, " \t\r\n") == "" && args.Server != nil {
			return *args.Server
		}
		return *args.Search
	case args.Open != nil:
		open := *args.Open
		if filepath.IsAbs(open) || strings.HasPrefix(open, "skill:") {
			path := strings.TrimSuffix(strings.TrimRight(filepath.ToSlash(open), "/"), "/SKILL.md")
			if i := strings.LastIndexByte(path, '/'); i >= 0 && i+1 < len(path) {
				return path[i+1:]
			}
		}
		return open
	}
	return ""
}

// Project command text for a single event line. Keep quoting and argument
// spacing, and replace the workspace root only at path token boundaries.
func askCommandTarget(command, root string) string {
	const shellBlanks = " \t\n"
	if rest, ok := strings.CutPrefix(command, "cd . &&"); ok && len(rest) > 0 && strings.IndexByte(shellBlanks, rest[0]) >= 0 {
		if rest = strings.TrimLeft(rest, shellBlanks); rest != "" {
			command = rest
		}
	}
	root = filepath.Clean(root)
	shorten := filepath.IsAbs(root) && filepath.Dir(root) != root
	slashRoot := filepath.ToSlash(root)
	pathByte := func(b byte) bool {
		return b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b >= '0' && b <= '9' ||
			strings.IndexByte("/-._~", b) >= 0 || b == filepath.Separator
	}

	end := min(len(command), askEventTargetBytes*askEventTargetBytes)
	var out strings.Builder
	lineBreak := false
	for i := 0; i < end && out.Len() <= askEventTargetBytes; {
		b := command[i]
		if b == '\n' || b == '\r' {
			lineBreak = true
			i++
			continue
		}
		if lineBreak {
			if b == ' ' || b == '\t' {
				i++
				continue
			}
			if out.Len() > 0 {
				out.WriteByte(' ')
			}
			lineBreak = false
		}
		if shorten && (i == 0 || !pathByte(command[i-1])) &&
			(strings.HasPrefix(command[i:end], root) || strings.HasPrefix(command[i:end], slashRoot)) {
			next := i + len(root)
			if next == len(command) || os.IsPathSeparator(command[next]) || !pathByte(command[next]) {
				out.WriteByte('.')
				i = next
				continue
			}
		}
		out.WriteByte(b)
		i++
	}
	return out.String()
}

func askWebSearchTarget(raw string) string {
	var args struct {
		Query   any
		Allowed []any `json:"allowed_domains"`
		Blocked []any `json:"blocked_domains"`
	}
	_ = json.Unmarshal([]byte(raw), &args)
	query, ok := args.Query.(string)
	if !ok {
		query = "web"
	}
	var target strings.Builder
	target.WriteString(clipSearchLabel(query, 120))
	appendDomains := func(label string, domains []any) {
		if len(domains) == 0 {
			return
		}
		fmt.Fprintf(&target, " | %s: ", label)
		for i, item := range domains[:min(3, len(domains))] {
			if i > 0 {
				target.WriteString(", ")
			}
			domain, ok := item.(string)
			if !ok {
				domain = "?"
			}
			target.WriteString(clipSearchLabel(domain, 48))
		}
		if len(domains) > 3 {
			fmt.Fprintf(&target, " +%d", len(domains)-3)
		}
	}
	appendDomains("allowed", args.Allowed)
	appendDomains("blocked", args.Blocked)
	return target.String()
}

func clipSearchLabel(s string, width int) string {
	if uniseg.StringWidth(s) <= width {
		return s
	}
	g := uniseg.NewGraphemes(s)
	end := 0
	for g.Next() {
		width -= g.Width()
		if width < 3 {
			break
		}
		_, end = g.Positions()
	}
	return s[:end] + "..."
}

func askSubagentTarget(raw string) string {
	var args struct {
		Request json.RawMessage
		Action  string
		Agent   *string
		Message string
	}
	if json.Unmarshal([]byte(raw), &args) != nil {
		return ""
	}
	if args.Request != nil {
		request := args.Request
		if request[0] == '"' {
			var object string
			if json.Unmarshal(request, &object) != nil {
				return ""
			}
			request = []byte(object)
		}
		args.Action, args.Agent, args.Message = "", nil, ""
		if json.Unmarshal(request, &args) != nil {
			return ""
		}
	}
	if args.Action != "message" || args.Agent == nil {
		return ""
	}
	message := args.Message
	if len(message) > 16*1024 {
		end := 16 * 1024
		for !utf8.RuneStart(message[end]) {
			end--
		}
		message = message[:end]
	}
	words := strings.FieldsFunc(message, func(r rune) bool { return r == ' ' || r >= '\t' && r <= '\r' })
	if len(words) == 0 {
		return ""
	}
	return "· " + escapeDisplayText(strings.Join(words, " "), false, 120)
}

// A terminal event can settle a streamed call before the agent admits it.
// Such a call gets its start and end together, with an empty target.
type askToolEvents struct {
	active map[string]string
	emit   func(map[string]string)
}

func (e *askToolEvents) start(id, name, target string) {
	if _, ok := e.active[id]; ok {
		return
	}
	e.active[id] = name
	e.emit(map[string]string{"type": "tool_start", "call_id": id, "name": name, "target": escapeDisplayText(target, false, askEventTargetBytes)})
}
func (e *askToolEvents) end(id, name, status, detail string) {
	e.start(id, name, "")
	if status == "error" || status == "invalid" || status == "uncertain" {
		status = "failed"
	}
	event := map[string]string{"type": "tool_end", "call_id": id, "name": e.active[id], "status": status}
	if status != "completed" && detail != "" {
		event["error"] = detail
	}
	e.emit(event)
	delete(e.active, id)
}
