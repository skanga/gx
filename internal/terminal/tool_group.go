package terminal

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"gx/internal/model"
	"gx/internal/permissions"
	"gx/internal/session"
	"gx/internal/syntax"
	"gx/internal/workspace"
)

type toolCount struct {
	identity       string
	n, writes      int
	first          string
	different      bool
	added, removed int
}

type countedToolRow struct {
	index, calls int
}

type toolGroup struct {
	workspaceRoot            string
	diagnostics              map[int]commandRow
	reopenedCalls            int
	mcpRows                  map[string]countedToolRow
	previewingRow            bool
	liveShell                bool
	cancellationNotices      []string
	shellInterruptShown      bool
	palette                  syntax.Palette
	exploration              map[string]*explorationRow
	webRows                  map[int]searchDisplay
	webQueries               map[string]countedToolRow
	pendingWeb               []model.Call
	fetchRows                map[int]bool
	fetches                  map[string]*fetchPages
	fetchFailed, fetchDenied int
	linkFiles                bool
	counts                   map[string]*toolCount
	order                    []string
	failedRows               int
	failedCalls, deniedCalls int
	cancelledCalls           int
	endingFailures           int
	ran                      bool
	results                  commandResults
	command                  commandAttempts
	batches                  map[int]commandAttempts
	refused                  refusedCommands
	rows                     []string
	published                bool
	entry                    int
	files                    map[string]*fileStoryRow
	fileRetry                fileRetry
	programs                 map[string]string
	jobs                     map[string]shellStoryRow
}

type fileStoryRow struct {
	index, calls, writes int
	summary              session.EditSummary
	name                 string
}

type fileRetry struct {
	tool, path string
	failures   int
}

// Only consecutive failures on the same requested path can be corrected.
// Compare the entire argument path, even when the row shows just its basename.
func (g *toolGroup) fileAttempt(prev fileRetry, tool, path, status string) string {
	if path == "" || (tool != "read_file" && tool != "edit_file" && tool != "write_file") {
		return ""
	}
	if prev.tool != tool || prev.path != path {
		prev = fileRetry{tool: tool, path: path}
	}
	switch status {
	case "invalid", "error", "failed":
		prev.failures++
		g.fileRetry = prev
	case "completed":
		if prev.failures > 0 {
			g.rows = g.rows[:len(g.rows)-prev.failures]
			g.failedCalls -= prev.failures
			return " · " + ordinalRun(prev.failures+1) + " try"
		}
	}
	return ""
}

func (f fileStoryRow) label(tool string, running bool) string {
	row := fileChangeLabel(tool, f.name, &f.summary, running)
	if f.calls < 2 {
		return row
	}
	unit := "changes"
	if f.writes == 0 {
		unit = "edits"
	} else if f.writes == f.calls {
		unit = "writes"
	}
	return fmt.Sprintf("%s · %d %s", row, f.calls, unit)
}

func (g *toolGroup) add(c model.Call, target, status, result string, e *session.EditSummary) {
	previous := g.fileRetry
	g.fileRetry = fileRetry{}
	if status == "denied" {
		result = permissions.DenialSummary(result)
	}
	if activity, ok := workspace.DescribeToolboxActivity(c, status, result); ok {
		if activity.Kind == "mcp" && status != "denied" {
			result = c.MCPFailureCause
		}
		g.addToolbox(activity, status, result)
		return
	}
	if c.Name == "shell" {
		g.addShell(c, status, result)
		return
	}
	g.command = commandAttempts{}
	g.refused = refusedCommands{}
	var args struct {
		readDisplayArgs
		Pattern, Query string
	}
	_ = json.Unmarshal([]byte(c.Arguments), &args)
	retry := g.fileAttempt(previous, c.Name, args.Path, status)
	if args.Path == "" && e != nil {
		args.Path = e.Path
	}
	file := "a file"
	if args.Path != "" {
		file = model.SafeCallText(filepath.Base(args.Path), 100)
	}
	if status != "completed" {
		if subject := fileAction(c.Name, args.Path, args.Pattern, args.Query); subject != "" {
			if c.Name == "read_file" || c.Name == "grep_files" || c.Name == "glob_files" {
				result = workspace.FileFailureSummary(c.Name, result, args.Path)
			}
			verb := "Couldn't"
			if status == "denied" || status == "cancelled" || status == "interrupted" {
				verb = ""
			}
			g.rows = append(g.rows, g.failureLabel(status, subject, result, verb))
			return
		}
	}
	g.endingFailures = 0
	kind := c.Name
	if kind == "write_file" {
		kind = "edit_file"
	}
	count := g.count(kind)
	if c.Name == "write_file" {
		count.writes++
	}
	label := args.Path
	failed := status != "completed"
	if e != nil {
		count.added += e.Added
		count.removed += e.Removed
	}
	identity := target
	var searchRow string
	var search searchDisplay
	if c.Name == "web_search" {
		search = searchDetails(c, status)
		label, searchRow = search.site, search.render(false, false, "", 0)
		identity = label
		if !failed {
			if g.webQueries == nil {
				g.webQueries = map[string]countedToolRow{}
			}
			key := c.HostedName + "\x00" + c.Arguments
			previous := g.webQueries[key]
			previous.calls++
			if previous.calls > 1 {
				g.webQueries[key] = previous
				count.n++
				search.repeat = fmt.Sprintf(" · %d calls", previous.calls)
				g.webRows[previous.index] = search
				g.rows[previous.index] = searchRow + search.repeat
				return
			}
			previous.index = len(g.rows)
			g.webQueries[key] = previous
		}
	}
	if identity == "" && e != nil {
		identity = e.Path
	}
	if identity == "" && label != "" {
		identity = filepath.Clean(label)
	}
	label = statusLine(label, 100)
	if count.n == 0 {
		count.first = label
		count.identity = identity
	} else if count.identity != identity {
		count.different = true
	}
	count.n++
	if failed {
		g.failedRows++
	}
	if c.Name == "web_fetch" {
		host, page := fetchPage(c.Arguments)
		if failed {
			g.fetchFailed++
		}
		if status == "denied" {
			g.fetchDenied++
		}
		g.addFetch(host, page, status)
		return
	}
	if g.linkFiles && !failed && target != "" && (c.Name == "read_file" || c.Name == "write_file" || c.Name == "edit_file") {
		file = storyFileLink(file, target)
	}
	row := toolRowLabel(c.Name, file, args.Pattern, args.Query, e)
	if c.Name == "monitor" {
		row = monitorRow(c.Arguments, status)
	}
	if c.Name == "web_search" {
		row = searchRow
		if g.webRows == nil {
			g.webRows = make(map[int]searchDisplay)
		}
		g.webRows[len(g.rows)] = search
	} else if failed {
		if c.Name != "monitor" {
			row = "Failed: " + row
		}
		if reason := statusLine(result, 150); reason != "" {
			row += " · " + g.palette.Paint("tool_stderr", reason)
		}
	} else if c.Name == "read_file" && identity != "" {
		g.explore(c.Name, "Read", identity, file, "")
		// The next read rebuilds the row from bare names. A range belongs
		// only to a single call and stays outside the filename hyperlink.
		if r := g.exploration[c.Name]; r.calls == 1 {
			g.rows[r.index] += readLineSuffix(args.Start, args.Count) + retry
		}
		return
	} else if c.Name == "grep_files" || c.Name == "search" || c.Name == "glob_files" {
		pattern := args.Pattern
		if pattern == "" {
			pattern = args.Query
		}
		if pattern != "" {
			verb := "Searched"
			if c.Name == "glob_files" {
				verb = "Matched"
			}
			g.explore(c.Name, verb, pattern, model.SafeCallText(pattern, 100), args.Path)
			return
		}
	} else if identity != "" && e != nil && (c.Name == "write_file" || c.Name == "edit_file") {
		if g.files == nil {
			g.files = make(map[string]*fileStoryRow)
		}
		key := identity
		f := g.files[key]
		if f == nil {
			f = &fileStoryRow{index: len(g.rows), name: file}
			g.files[key] = f
		}
		f.calls++
		f.summary.Added += e.Added
		f.summary.Removed += e.Removed
		if c.Name == "write_file" {
			f.writes++
		}
		if f.calls > 1 {
			g.rows[f.index] = f.label(c.Name, false)
			return
		}
	}
	g.rows = append(g.rows, row+retry)
}

// Use the attempted action for an unsuccessful call. Only completed
// operations contribute names and counts to the exploration and edit rows.
func fileAction(name, path, pattern, query string) string {
	var verb, target string
	switch name {
	case "read_file", "edit_file", "write_file":
		verb = strings.TrimSuffix(name, "_file")
		if path != "" {
			target = filepath.Base(path)
		}
	case "grep_files", "glob_files", "search":
		verb = "search"
		if name == "glob_files" {
			verb = "match"
		}
		target = pattern
		if target == "" {
			target = query
		}
	default:
		return ""
	}
	if target == "" {
		return "run " + name
	}
	return verb + " " + statusLine(target, 100)
}

func (g *toolGroup) addToolbox(activity workspace.ToolboxActivity, status, result string) {
	g.command = commandAttempts{}
	g.refused = refusedCommands{}
	subject := statusLine(activity.Subject, 100)
	label := strings.TrimSpace(activity.Verb + " " + subject)
	if status == "completed" {
		g.count(activity.Kind).n++
		g.endingFailures = 0
		if activity.Kind == "mcp" {
			if g.mcpRows == nil {
				g.mcpRows = make(map[string]countedToolRow)
			}
			if row, ok := g.mcpRows[activity.Key]; ok {
				row.calls++
				g.mcpRows[activity.Key] = row
				g.rows[row.index] = fmt.Sprintf("%s ×%d", label, row.calls)
				return
			}
			g.mcpRows[activity.Key] = countedToolRow{index: len(g.rows), calls: 1}
		}
	} else {
		if activity.Kind == "toolbox search" {
			subject = "toolbox search " + subject
		}
		var override string
		if activity.Kind == "mcp" {
			override = activity.Verb
		}
		label = g.failureLabel(status, subject, result, override)
	}
	if status == "cancelled" && activity.Kind == "mcp" {
		g.cancellationNotices = append(g.cancellationNotices, "▪ "+label+cancellationFollowUp)
	}
	g.rows = append(g.rows, label)
}

func (g *toolGroup) failureLabel(status, subject, result, override string) string {
	verb := "Failed"
	switch status {
	case "denied":
		verb = "Denied"
		g.deniedCalls++
		g.endingFailures = 0
	case "cancelled", "interrupted":
		verb = "Cancelled"
		g.cancelledCalls++
		g.endingFailures = 0
	default:
		g.failedCalls++
		g.endingFailures++
	}
	if override != "" {
		verb = override
	}
	label := strings.TrimSpace(verb + " " + subject)
	if reason := statusLine(result, 150); reason != "" {
		label += " · " + g.palette.Paint("tool_stderr", reason)
	}
	return label
}

func (g *toolGroup) count(name string) *toolCount {
	if g.counts == nil {
		g.counts = make(map[string]*toolCount)
	}
	count := g.counts[name]
	if count == nil {
		count = &toolCount{}
		g.counts[name] = count
		g.order = append(g.order, name)
	}
	return count
}

func (g toolGroup) header(collapsed bool) string {
	return g.summary(collapsed).line(0)
}

func (g toolGroup) summary(collapsed bool) toolHeader {
	if len(g.order) == 0 {
		if len(g.rows) == 1 {
			return toolHeader{lead: "● " + g.rows[0]}
		}
		var states []string
		if g.failedCalls > 0 {
			states = append(states, recapCount(g.failedCalls, "call failed", "calls failed"))
		}
		if g.deniedCalls > 0 {
			states = append(states, fmt.Sprintf("%d denied", g.deniedCalls))
		}
		if g.cancelledCalls > 0 {
			states = append(states, fmt.Sprintf("%d cancelled", g.cancelledCalls))
		}
		if len(states) > 0 {
			return toolHeader{lead: "● " + strings.Join(states, " · ")}
		}
		return toolHeader{}
	}
	names := []string{}
	for _, name := range []string{"edit_file", "write_file", "shell", "mcp", "tool open", "skill open", "toolbox search", "web_fetch", "web_search", "read_file"} {
		if g.counts[name] != nil {
			names = append(names, name)
		}
	}
	for _, name := range g.order {
		switch name {
		case "edit_file", "write_file", "shell", "mcp", "tool open", "skill open", "toolbox search", "web_fetch", "web_search", "read_file":
		default:
			names = append(names, name)
		}
	}
	// Searches share a header phrase even when their rows use different tools.
	amount := map[string]int{}
	var kinds []string
	for _, name := range names {
		n := g.counts[name].n
		if name == "web_fetch" {
			n -= g.fetchFailed
			if n == 0 && len(names) > 1 {
				continue
			}
		}
		if r := g.exploration[name]; r != nil {
			n += len(r.names) - r.calls
		}
		if name == "grep_files" || name == "glob_files" || name == "read_tool_result" {
			name = "search"
		}
		if _, exists := amount[name]; !exists {
			kinds = append(kinds, name)
		}
		amount[name] += n
	}
	sort.SliceStable(kinds, func(i, j int) bool {
		edit := func(name string) bool { return name == "edit_file" || name == "write_file" }
		if edit(kinds[i]) || edit(kinds[j]) {
			return edit(kinds[i]) && !edit(kinds[j])
		}
		return amount[kinds[i]] > amount[kinds[j]]
	})
	names = kinds
	var parts []string
	for i, name := range names {
		if i == 3 {
			parts = append(parts, "and more")
			break
		}
		c := g.counts[name]
		if name == "search" {
			parts = append(parts, "searched")
			continue
		}
		file := "a file"
		if c.different {
			file = "files"
		} else if len(names) == 1 && c.first != "" {
			file = c.first
		}
		var part string
		switch name {
		case "edit_file", "write_file":
			verb := "edited"
			if c.writes == c.n {
				verb = "wrote"
			}
			part = verb + " " + file
			if collapsed && c.added+c.removed > 0 {
				part += fmt.Sprintf(" +%d -%d", c.added, c.removed)
			}
		case "read_file":
			part = "read " + file
			if len(names) == 1 && !c.different && c.n > 1 {
				part += fmt.Sprintf(" · %d parts", c.n)
			}
		case "shell":
			part = "ran a command"
			if c.n > 1 {
				part = "ran commands"
			} else if len(names) == 1 && c.first != "" {
				part = "ran " + c.first
			}
		case "output read":
			part = "read more output"
		case "toolbox search":
			part = "searched the toolbox"
		case "tool open", "skill open":
			noun, _, _ := strings.Cut(name, " ")
			part = "opened a " + noun
			if c.n > 1 {
				part = "opened " + noun + "s"
			}
		case "mcp":
			part = "used an MCP tool"
			if c.n > 1 {
				part = "used MCP tools"
			}
		case "web_search":
			site := c.first
			if c.different {
				site = "the web"
			}
			part = "searched " + site
			if len(g.pendingWeb) > 0 {
				part = "searching " + site
			}
			if c.n > 1 {
				part += fmt.Sprintf(" · %d queries", c.n)
			}
		case "web_fetch":
			part = "read web pages"
			if amount[name] == 1 {
				part = "read a web page"
			}
		case "list_files":
			part = "listed files"
		default:
			part = "used " + statusLine(name, 80)
		}
		parts = append(parts, part)
	}
	h := toolHeader{lead: "● " + strings.ToUpper(parts[0][:1]) + parts[0][1:], parts: parts[1:]}
	for i, name := range names {
		if name == "shell" {
			h.command = i
			break
		}
	}
	h.mark = g.results.mark
	if h.mark == " ✓" && g.hasRunningJob() {
		h.mark = ""
	}
	failures := len(g.results.failed)
	if collapsed {
		failures += g.endingFailures
	}
	if failures > 0 {
		h.hidden = fmt.Sprintf(" · %d failed", failures)
		// A lone failure on the last command row is already shown by ✗.
		if failures > 1 || !g.results.failed[g.results.lastRow] || h.mark != " ✗" {
			h.states = h.hidden
		}
	}
	var tail string
	if denied := g.deniedCalls + g.fetchDenied; denied > 0 {
		tail = fmt.Sprintf(" · %d denied", denied)
	}
	if g.cancelledCalls > 0 {
		tail += fmt.Sprintf(" · %d cancelled", g.cancelledCalls)
	}
	h.states += tail
	h.hidden += tail
	// The fourth phrase is always "and more", never the command itself.
	if h.command >= 3 {
		h.mark = ""
		h.states = h.hidden
	}
	return h
}

func monitorRow(arguments, status string) string {
	var args struct{ Action, Command, ID string }
	_ = json.Unmarshal([]byte(arguments), &args)
	var active, completed, failed, subject string
	switch args.Action {
	case "start":
		active, completed, failed, subject = "Starting monitor", "Started monitor", "Couldn't start monitor", args.Command
	case "stop":
		active, completed, failed, subject = "Stopping monitor", "Stopped monitor", "Couldn't stop monitor", args.ID
	case "list":
		active, completed, failed = "Listing monitors", "Listed monitors", "Couldn't list monitors"
	default:
		active, completed, failed = "Running monitor", "Used monitor", "Couldn't run monitor"
	}
	label := failed
	switch status {
	case "started":
		label = active
	case "completed":
		label = completed
	}
	return strings.TrimSpace(label + " " + statusLine(subject, 100))
}

func fileChangeLabel(name, file string, e *session.EditSummary, running bool) string {
	verb := "Edited"
	if running {
		verb = "Editing"
	}
	if name == "write_file" {
		verb = "Wrote"
		if running {
			verb = "Writing"
		}
	}
	row := strings.TrimSpace(verb + " " + file)
	if e != nil {
		var counts []string
		if e.Added > 0 {
			counts = append(counts, fmt.Sprintf("+%d", e.Added))
		}
		if e.Removed > 0 {
			counts = append(counts, fmt.Sprintf("-%d", e.Removed))
		}
		if len(counts) > 0 {
			row += " " + strings.Join(counts, "/")
		}
	}
	return row
}

func toolRowLabel(name, file, pattern, query string, e *session.EditSummary) string {
	switch name {
	case "vision":
		return "Inspected images"
	case "read_file":
		return "Read " + file
	case "edit_file", "write_file":
		return fileChangeLabel(name, file, e, false)
	case "search", "glob_files", "grep_files":
		if pattern == "" {
			pattern = query
		}
		return strings.TrimSpace("Searched " + statusLine(pattern, 100))
	case "list_files":
		return "Listed files"
	default:
		return "Used " + statusLine(name, 80)
	}
}

func (t *Terminal) groupsTool(c model.Call) bool {
	if t.collapseTools {
		return true
	}
	if !t.raw {
		return false
	}
	if _, ok := workspace.DescribeToolboxActivity(c, "started", ""); ok {
		return true
	}
	switch c.Name {
	case "subagent":
		return subagentMessageTarget(c) != ""
	case "read_tool_result", "shell", "monitor":
		return true
	case "web_fetch", "web_search", "read_file", "edit_file", "write_file", "search", "grep_files", "glob_files", "list_files":
		return true
	}
	return false
}

func (g toolGroup) text(collapsed bool) string {
	text := g.rowText(collapsed)
	if len(g.cancellationNotices) > 0 {
		text += "\n" + strings.Join(g.cancellationNotices, "\n\n") + "\n"
	}
	return text
}

func (g toolGroup) summaryOnly(collapsed bool) bool {
	return len(g.rows) == 0 || collapsed && (len(g.rows) != 1 || g.counts["read_tool_result"] == nil && len(g.jobs) == 0 && g.command.runs < 2 && !g.command.corrected)
}

func (g toolGroup) singleRowMark() string {
	if g.command.runs > 1 && g.command.lastFailed {
		return " ✗"
	}
	if (g.ran || g.hasStoppedJob()) && g.failedRows == 0 && !g.hasRunningJob() {
		return " ✓"
	}
	return ""
}

func (g toolGroup) rowText(collapsed bool) string {
	if g.summaryOnly(collapsed) {
		return g.header(collapsed)
	}
	if len(g.rows) == 1 {
		mark := g.singleRowMark()
		row := g.rows[0]
		if collapsed {
			row, _, _ = strings.Cut(row, "\n")
		}
		return "● " + row + mark + "\n"
	}
	var out strings.Builder
	header := g.header(false)
	out.WriteString(header)
	for i, row := range g.rows {
		branch := "├ "
		if i == len(g.rows)-1 {
			branch = "└ "
		}
		if search, ok := g.webRows[i]; ok {
			row = search.render(true, len(g.rows) != len(g.webRows), header, 0)
		}
		out.WriteString(branch + row + "\n")
	}
	return out.String()
}

func (g *toolGroup) addReopened(row, status string) {
	g.command = commandAttempts{}
	g.refused = refusedCommands{}
	if status == "completed" {
		g.endingFailures = 0
		g.count("read_tool_result").n++
		g.reopenedCalls++
		if g.reopenedCalls > 1 {
			g.rows[len(g.rows)-1] = ReopenedGroupRow(g.reopenedCalls, false)
			return
		}
	} else {
		g.reopenedCalls = 0
		if status == "cancelled" {
			g.endingFailures = 0
			g.cancelledCalls++
			g.cancellationNotices = append(g.cancellationNotices, "▪ "+row+cancellationFollowUp)
		} else {
			g.failedCalls++
			g.endingFailures++
		}
	}
	g.rows = append(g.rows, row)
}

// Publish a running call in its existing row. Its completed predecessor still
// owns the saved row until the new call has a result.
func (t *Terminal) previewRow(index int, text string) {
	saved := t.group.rows[index]
	if layout, ok := t.group.diagnostics[index]; ok {
		delete(t.group.diagnostics, index)
		defer func() { t.group.diagnostics[index] = layout }()
	}
	t.group.rows[index] = text
	t.publishGroupLocked()
	t.group.rows[index] = saved
	t.group.previewingRow = true
	t.progress.phase = ""
}

// A local search may finish successfully after the interrupt. Acknowledge
// input immediately without assigning a result to the pending call.
func (t *Terminal) acknowledgeToolInterrupt() {
	t.mu.Lock()
	defer t.mu.Unlock()
	// Previewed searches have no operation receipt yet. Show the cancelled
	// searches now and let session replay use the turn's interruption notice.
	if len(t.progress.previewQueries) > 0 {
		t.flushGroupLocked()
		for _, q := range t.progress.previewQueries {
			label := "Cancelled " + t.progress.previewSubject + " for " + q
			t.group.rows = append(t.group.rows, label)
			t.group.cancelledCalls++
			t.group.cancellationNotices = append(t.group.cancellationNotices, "▪ "+label+cancellationFollowUp)
		}
		t.progress.previewQueries = nil
		t.progress.preview = ""
		t.flushGroupLocked()
	}
	if notice := t.progress.interruptNotice; notice != "" {
		t.progress.interruptNotice = ""
		t.printWithLayoutLocked(notice+"\n", nil)
		t.progress.shellInterruptShown = notice == cancelledCommandNotice
	}
}

func (t *Terminal) observeTool(c model.Call, target, status, result string, edit *session.EditSummary, live bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if live && t.raw {
		t.lastFetchFailure = nil
		t.progress.interruptNotice = ""
		if status == "started" {
			t.progress.shellInterruptShown = false
			switch c.Name {
			case "read_file", "grep_files", "glob_files":
				t.progress.interruptNotice = "What can gx do differently?"
			case "shell":
				if shellRunForDisplay(c.Arguments).Action == "run" {
					t.progress.interruptNotice = cancelledCommandNotice
				}
			}
		}
	}
	if t.group.previewingRow {
		t.group.previewingRow = false
		if status == "deferred" && !t.viewerOpen {
			t.publishGroupLocked()
		}
	}
	if status == "deferred" {
		if live && t.raw && !t.collapseTools {
			t.progress.phase = ""
			t.paintTurnProgressLocked()
		}
		return
	}
	if c.Name == "ask_user_question" {
		t.flushGroupLocked()
		return
	}
	t.group.workspaceRoot = t.launchDirectory()
	handle, query := t.savedWebQuery(c)
	var saved savedOutputRow
	if c.Name == "read_tool_result" && query == "" && reopenedID(c) == "" {
		saved = t.describeSavedOutput(c)
	}
	if live && t.raw && !t.collapseTools && c.Name == "web_search" && c.HostedName != "" {
		if status == "started" {
			t.group.pendingWeb = append(t.group.pendingWeb, c)
			if len(t.group.pendingWeb) > 1 && !t.viewerOpen {
				t.progress.phase = ""
				t.clearProgressLocked()
				t.publishGroupLocked()
				return
			}
		} else {
			for i, pending := range t.group.pendingWeb {
				if pending.ID == c.ID {
					t.group.pendingWeb = slices.Delete(t.group.pendingWeb, i, i+1)
					break
				}
			}
		}
	}
	if status == "started" {
		if live && t.raw && !t.collapseTools {
			var args struct{ Path, Pattern, Query string }
			_ = json.Unmarshal([]byte(c.Arguments), &args)
			if id := reopenedID(c); id != "" {
				t.progress.phase = ReopenedRow(id, status, nil)
				if n := t.group.reopenedCalls; n > 0 && !t.viewerOpen {
					t.previewRow(len(t.group.rows)-1, ReopenedGroupRow(n+1, true))
				}
			} else if query != "" {
				t.progress.phase = "Searching web results for " + query
			} else if saved.subject != "" {
				t.progress.phase = saved.label(true)
			} else if t.group.exploration[c.Name] != nil && !t.viewerOpen {
				if args.Pattern == "" {
					args.Pattern = args.Query
				}
				t.previewExploration(c.Name, target, args.Path, args.Pattern)
			} else if c.Name == "edit_file" || c.Name == "write_file" {
				key := target
				if key == "" {
					key = filepath.Clean(args.Path)
				}
				if f := t.group.files[key]; f != nil && !t.viewerOpen {
					preview := *f
					preview.calls++
					if c.Name == "write_file" {
						preview.writes++
					}
					t.previewRow(f.index, preview.label(c.Name, true))
				} else {
					file := ""
					if args.Path != "" {
						file = statusLine(filepath.Base(args.Path), 100)
					}
					t.progress.phase = fileChangeLabel(c.Name, file, nil, true)
				}
			} else if c.Name == "shell" {
				sh := shellRunForDisplay(c.Arguments)
				t.progress.phase = t.group.shellActivity(sh)
				t.previewCommandBatch(sh)
			} else if activity, ok := workspace.DescribeToolboxActivity(c, "started", ""); ok {
				t.progress.phase = strings.TrimSpace(activity.Verb + " " + statusLine(activity.Subject, 100))
				if row, ok := t.group.mcpRows[activity.Key]; activity.Kind == "mcp" && ok && !t.viewerOpen {
					t.previewRow(row.index, fmt.Sprintf("%s ×%d", t.progress.phase, row.calls+1))
				}
			} else if c.Name == "monitor" {
				t.progress.phase = monitorRow(c.Arguments, status)
			} else if c.Name == "web_search" {
				_, t.progress.phase = webSearchLabel(c, status)
			} else if c.Name == "web_fetch" {
				host, page := fetchPage(c.Arguments)
				t.progress.phase = fetchRow(host, page, status)
				t.previewFetch(host, page)
			} else {
				if label := streamingToolLabel(c.Name, c.Arguments); label != "" {
					t.progress.phase = label
				} else {
					t.progress.phase = "Running " + statusLine(c.Name+" "+args.Path, 100)
				}
			}
			t.paintTurnProgressLocked()
		}
		return
	}
	var archiveRow string
	if id := reopenedID(c); id != "" {
		if row := ReopenedRow(id, status, t.Agent.Session.OpenedToolRecord(c.ID)); row != "" {
			if t.raw {
				archiveRow = row
			} else {
				t.printWithLayoutLocked(clean(row)+"\n", nil)
				if status != "completed" {
					t.printWithLayoutLocked(clean(result)+"\n", nil)
				}
				return
			}
		}
	}
	if archiveRow == "" {
		t.group.reopenedCalls = 0
	}
	if name := subagentMessageTarget(c); name != "" && status == "completed" {
		t.printWithLayoutLocked(t.agentMessageLine(name, result, t.Agent.Session.SubagentStarted(c.ID))+"\n", nil)
		return
	}
	t.group.linkFiles = t.raw && (live || t.Agent.Session.InOriginalWorkspace(t.launchDirectory()))
	if t.themePalette != nil {
		t.group.palette = *t.themePalette
	}
	if archiveRow != "" || query != "" || saved.subject != "" {
		t.group.fileRetry = fileRetry{}
	}
	if archiveRow != "" {
		t.group.addReopened(archiveRow, status)
	} else if query != "" && status == "completed" {
		t.group.command = commandAttempts{}
		t.group.refused = refusedCommands{}
		t.group.endingFailures = 0
		t.group.count("search").n++
		t.group.explore(handle, "Searched web results for", query, query, "")
	} else if saved.subject != "" {
		t.group.addSavedOutput(saved, status, result)
	} else {
		t.group.shellInterruptShown = live && t.progress.shellInterruptShown
		t.group.add(c, target, status, result, edit)
	}
	if live && t.raw && !t.collapseTools && !t.viewerOpen {
		t.publishGroupLocked()
	}
	if live && t.raw && c.Name == "shell" {
		t.group.liveShell = true
	}
	if live && t.raw && c.Name == "web_fetch" && fetchFailedStatus(status) {
		if reason := fetchReason(result); reason != "" {
			t.lastFetchFailure = &fetchFailure{reason: reason}
		}
	}
}

func (t *Terminal) publishGroupLocked() {
	t.publishToolGroupLocked(&t.group)
}

func (t *Terminal) publishToolGroupLocked(group *toolGroup) {
	row, render := group.layout(t.collapseTools)
	if render != nil {
		row = render(t.display.width)
	}
	if row == "" {
		return
	}
	if group.published {
		d := &t.display
		above := t.frameAbove
		rows := strings.Count(t.frame, "\n") + 1
		repainted := t.repaintTranscriptLocked(d.width, d.height, rows, func() {
			d.entries[group.entry] = displayEntry{row, render}
		})
		if repainted && t.frame != "" {
			fmt.Fprint(t.Out, t.frame)
			t.frameAbove = above
		}
	} else {
		if t.raw {
			group.entry = len(t.display.entries)
			t.display.append(row, render)
		}
		t.printLocked(row)
	}
	group.published = true
}

func (t *Terminal) flushGroup() {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.flushGroupLocked()
}

func (t *Terminal) flushGroupLocked() {
	if !t.group.published {
		t.publishGroupLocked()
	}
	f := t.lastFetchFailure
	waiting := t.group.liveShell && t.group.hasWaitingCheck()
	if t.group.published && (waiting || f != nil && f.group == nil) {
		saved := t.group
		if waiting {
			t.waitingGroups = append(t.waitingGroups, &saved)
		}
		if f != nil && f.group == nil {
			f.group = &saved
		}
	}
	t.group = toolGroup{programs: t.group.programs}
}

// A reply can separate multiple groups of checks in one turn. Settle
// their labels without changing the running state of the commands.
func (t *Terminal) finishToolTurn() {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.flushGroupLocked()
	f := t.lastFetchFailure
	t.lastFetchFailure = nil
	if f != nil && f.group != nil {
		f.group.explainFetchFailure(f.reason)
		if !f.group.hasWaitingCheck() {
			t.waitingGroups = append(t.waitingGroups, f.group)
		}
	}
	for _, group := range t.waitingGroups {
		group.finishChecks()
		if group.entry < len(t.display.entries) {
			t.publishToolGroupLocked(group)
		}
	}
	t.waitingGroups = nil
}
