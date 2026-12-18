package terminal

import (
	"context"
	"encoding/json"
	"fmt"
	"path"
	"slices"
	"strings"
	"unicode"

	"gx/internal/model"
	"gx/internal/workspace"
)

// ShellProgram identifies the executable and, for a shell script, its basename.
func ShellProgram(command string) string {
	// Show the program and omit shell arguments, which may contain credentials.
	words := strings.Fields(command)
	for i, word := range words {
		if key, value, ok := strings.Cut(word, "="); ok {
			if key == "" || !plainShellWord(key) || !plainShellWord(value) {
				break
			}
			continue
		}
		if !plainShellWord(word) {
			break
		}
		program := path.Base(word)
		if (program == "sh" || program == "bash") && i+1 < len(words) {
			script := words[i+1]
			if !strings.HasPrefix(script, "-") && strings.HasSuffix(script, ".sh") && plainShellWord(script) {
				program += " " + path.Base(script)
			}
		}
		return program
	}
	return "shell"
}

func plainShellWord(word string) bool {
	return strings.IndexFunc(word, func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r) && !strings.ContainsRune("/._-+", r)
	}) < 0
}

type shellStoryRow struct {
	index, calls int
	state        string
	waiting      bool
}

func (g *toolGroup) shellName(run workspace.ShellRun) string {
	if run.Action == "run" {
		return statusLine(shellSteps(run.Command), 100)
	}
	if name := g.programs[run.SessionID]; name != "" {
		return name
	}
	return "shell session"
}

func (g *toolGroup) shellActivity(run workspace.ShellRun) string {
	name := g.shellName(run)
	switch run.Action {
	case "stop":
		return "Stopping " + name
	case "interact":
		if run.Chars != "" {
			return "Sending input to " + name
		}
		return "Waiting for " + name
	default:
		return "Running " + name
	}
}

func (g toolGroup) hasRunningJob() bool {
	for _, job := range g.jobs {
		if job.state == "running" {
			return true
		}
	}
	return false
}

func (g toolGroup) hasStoppedJob() bool {
	for _, job := range g.jobs {
		if job.state == "stopped" {
			return true
		}
	}
	return false
}

const cancellationFollowUp = " · What can gx do differently?"
const cancelledCommandNotice = "▪ Cancelled" + cancellationFollowUp

func cancelledOutputDetail(output, handle, replayErr string) string {
	var detail string
	if output != "" {
		detail = "\n" + output
	}
	if handle != "" {
		detail += "\nCaptured output: " + statusLine(handle, 150)
	}
	if replayErr != "" {
		detail += "\n" + statusLine(replayErr, 300)
	}
	return detail
}

func cancelledShellRun(run workspace.ShellRun, status, result, state string) bool {
	return status == "cancelled" && (result == context.Canceled.Error() || state == "stopped") && run.Action == "run" && run.Command != ""
}

// A command's result mark follows the latest completion. Counts follow
// visible rows, so retries and background job updates replace old outcomes.
type commandResults struct {
	mark    string
	lastRow int
	failed  map[int]bool
}

func (r *commandResults) observe(row int, running, failed bool) {
	r.lastRow = max(r.lastRow, row)
	delete(r.failed, row)
	if running {
		return
	}
	r.mark = " ✓"
	if failed {
		r.mark = " ✗"
		if r.failed == nil {
			r.failed = make(map[int]bool)
		}
		r.failed[row] = true
	}
}

func (g *toolGroup) addShell(call model.Call, status, result string) {
	run := shellRunForDisplay(call.Arguments)
	name := g.shellName(run)
	var outcome struct {
		State, Error, Output string
		FullOutput           string `json:"full_output_handle"`
		ReplayError          string `json:"replay_error"`
		SessionID            string `json:"session_id"`
		QuietNotice          string `json:"quiet_notice"`
		ExitCode             *int   `json:"exit_code"`
		Signal               int
	}
	parsed := json.Unmarshal([]byte(result), &outcome) == nil
	id := run.SessionID
	if run.Action == "run" {
		id = outcome.SessionID
		if id != "" {
			if g.programs == nil {
				g.programs = map[string]string{}
			}
			g.programs[id] = name
		}
	}
	if id == "" {
		name = g.foregroundName(run, name)
	}
	if status == "invalid" && run.Action == "run" && run.Command != "" && g.recordRefusal(name, result) {
		return
	}
	g.endingFailures = 0
	if status == "denied" || status == "cancelled" {
		g.refused = refusedCommands{}
		g.command = commandAttempts{}
		if cancelledShellRun(run, status, result, outcome.State) {
			g.cancelledCalls++
			row := "Cancelled " + name + cancelledOutputDetail(statusLine(outcome.Output, 150), outcome.FullOutput, outcome.ReplayError)
			g.rows = append(g.rows, row)
			if !g.shellInterruptShown {
				g.cancellationNotices = append(g.cancellationNotices, cancelledCommandNotice)
			}
		} else {
			g.rows = append(g.rows, g.failureLabel(status, name, result, ""))
		}
		return
	}
	corrected := false
	if g.refused.calls > 0 {
		if status == "completed" && parsed && run.Action == "run" && name == g.refused.key && outcome.Error == "" && (outcome.State == "running" || outcome.ExitCode != nil && *outcome.ExitCode == 0) {
			// These immediately preceding requests never launched a process.
			n := g.refused.calls
			g.rows = g.rows[:len(g.rows)-n]
			g.results.lastRow = len(g.rows) - 1
			g.failedCalls -= n
			corrected = true
		}
	}
	tries := g.refused.calls + 1
	g.refused = refusedCommands{}
	stopped := outcome.State == "stopped"
	failed := status != "completed" || outcome.Error != "" || !stopped && (outcome.Signal != 0 || outcome.ExitCode != nil && *outcome.ExitCode != 0)
	var row, suffix, detail string
	switch {
	case status == "interrupted":
		row = "Failed " + name + " · " + g.palette.Paint("tool_stderr", statusLine(result, 150))
	case failed:
		row = "Couldn't run " + name
		if outcome.ExitCode != nil {
			row = fmt.Sprintf("Exited %d %s", *outcome.ExitCode, name)
		} else if outcome.Signal != 0 {
			row = fmt.Sprintf("Signal %d %s", outcome.Signal, name)
		}
		detail = commandMessage(plainCommandOutput(outcome.Error))
		if detail == "" {
			detail = commandDiagnostic(run.Command, outcome.Output)
		}
		if !parsed {
			detail = result
		}
	case stopped:
		row = "Stopped " + name
	case outcome.State == "running" && run.Action == "interact" && run.Chars == "":
		row = "Waiting for " + name
	case outcome.State == "running":
		row = "Still running " + name
	default:
		row = "Ran " + name
	}
	if corrected {
		suffix = " · " + ordinalRun(tries) + " try"
	}
	if failed {
		g.failedRows++
	}
	g.ran = g.ran || !stopped && outcome.ExitCode != nil
	job, existing := g.jobs[id]
	count := g.count("shell")
	if !existing || id == "" {
		count.n++
		if count.n == 1 {
			count.first = name
		} else if count.first != name {
			count.different = true
		}
	}
	reported := parsed && (status == "completed" || status == "error" && outcome.State != "")
	if id != "" && reported {
		g.command = commandAttempts{}
		if g.jobs == nil {
			g.jobs = map[string]shellStoryRow{}
		}
		if !existing {
			job.index = len(g.rows)
			g.rows = append(g.rows, "")
		}
		job.calls++
		job.state = outcome.State
		job.waiting = !failed && outcome.State == "running" && run.Action == "interact" && run.Chars == ""
		if job.calls > 1 {
			suffix += fmt.Sprintf(" · %d calls", job.calls)
		}
		row = g.commandRow(job.index, row, suffix, name, run.Command, detail)
		if outcome.QuietNotice != "" {
			row += "\n  " + statusLine(outcome.QuietNotice, 300)
		}
		g.results.observe(job.index, outcome.State == "running", failed)
		g.rows[job.index] = row
		g.jobs[id] = job
		return
	}
	// Match the full launch command, never its abbreviated display label.
	executed := id == "" && run.Action == "run" && reported && !stopped && (outcome.ExitCode != nil || outcome.Signal != 0)
	if executed && g.command.runs > 0 && len(g.command.steps) == 0 && g.command.source == run.Command {
		prev := &g.command
		if prev.lastFailed {
			g.failedRows--
		}
		prev.runs++
		prev.lastFailed = failed
		prev.hadFailure = prev.hadFailure || failed
		row = "Ran " + name
		suffix = fmt.Sprintf(" ×%d", prev.runs)
		if !failed && prev.hadFailure {
			suffix += fmt.Sprintf(" · passed on the %s run", ordinalRun(prev.runs))
		}
		g.results.observe(len(g.rows)-1, false, failed)
		g.rows[len(g.rows)-1] = g.commandRow(len(g.rows)-1, row, suffix, name, run.Command, detail)
		return
	}
	if executed && !failed && !corrected {
		if g.command.extendBatch(run.Command) {
			g.setCommandBatch(len(g.rows)-1, g.command)
			return
		}
		// A read can separate two reports of the same set of steps.
		// Only fold into a successful batch, never into a retry or a failure.
		if len(g.batches) > 0 && g.command.runs == 0 {
			var current commandAttempts
			current.addSteps(run.Command)
			for index := len(g.rows) - 1; index >= 0; index-- {
				if g.results.failed[index] {
					break
				}
				batch, ok := g.batches[index]
				if ok && slices.Equal(batch.steps, current.steps) {
					batch.runs++
					g.setCommandBatch(index, batch)
					return
				}
			}
		}
	}
	g.command = commandAttempts{}
	if executed {
		g.command = commandAttempts{source: run.Command, runs: 1, corrected: corrected, lastFailed: failed, hadFailure: failed}
	}
	g.rows = append(g.rows, g.commandRow(len(g.rows), row, suffix, name, run.Command, detail))
	g.results.observe(len(g.rows)-1, outcome.State == "running", failed)
}

func (g *toolGroup) setCommandBatch(index int, batch commandAttempts) {
	if g.batches == nil {
		g.batches = map[int]commandAttempts{}
	}
	g.batches[index] = batch
	g.rows[index] = batch.batchRow().phrase
	g.results.observe(index, false, false)
}

type commandAttempts struct {
	running                           bool
	steps                             []string
	source                            string
	runs                              int
	lastFailed, hadFailure, corrected bool
}

func ordinalRun(n int) string {
	suffix := "th"
	if n%100 < 11 || n%100 > 13 {
		switch n % 10 {
		case 1:
			suffix = "st"
		case 2:
			suffix = "nd"
		case 3:
			suffix = "rd"
		}
	}
	return fmt.Sprintf("%d%s", n, suffix)
}

// Even a rejected run can name the command the model meant. Recover that
// label from the saved request without changing execution-time validation.
func shellRunForDisplay(arguments string) workspace.ShellRun {
	run, err := workspace.ParseShellRun(arguments)
	if err == nil || (run.Action != "" && run.Action != "run") {
		return run
	}
	var args struct {
		Command string
		Request *struct{ Command string }
	}
	if json.Unmarshal([]byte(arguments), &args) == nil {
		if args.Request != nil {
			run.Command = args.Request.Command
		} else {
			run.Command = args.Command
		}
		if run.Command != "" {
			run.Action = "run"
		}
	}
	return run
}

type refusedCommands struct {
	key   string
	calls int
}

func (g *toolGroup) recordRefusal(name, result string) bool {
	var rejected struct {
		Error struct {
			Code     string
			Executed *bool
			Problems []string
		}
	}
	if json.Unmarshal([]byte(result), &rejected) != nil || rejected.Error.Code != "invalid_shell_request" || rejected.Error.Executed == nil || *rejected.Error.Executed {
		return false
	}
	if g.refused.key != name {
		g.refused = refusedCommands{key: name}
	}
	g.refused.calls++
	g.results.lastRow = len(g.rows)
	g.failedCalls++
	g.endingFailures++
	g.command = commandAttempts{}
	fields := len(rejected.Error.Problems)
	reason := "invalid request"
	if fields == 1 {
		reason = "1 invalid field"
	} else if fields > 1 {
		reason = fmt.Sprintf("%d invalid fields", fields)
	}
	g.rows = append(g.rows, "Couldn't run "+name+" · "+reason)
	return true
}

func (g *toolGroup) foregroundName(run workspace.ShellRun, fallback string) string {
	run.Command = model.WorkspacePathText(run.Command, g.workspaceRoot)
	// fx keeps a short, single foreground command when its words are plain.
	if run.Action == "run" && len(run.Command) <= 60 && !strings.ContainsAny(run.Command, "\r\n") {
		words := strings.Fields(run.Command)
		short := len(words) > 0
		for _, word := range words {
			if !plainShellWord(word) {
				short = false
				break
			}
		}
		if short {
			return strings.Join(words, " ")
		}
	}
	return fallback
}

// A group of successful commands names each step at its most recent position.
func (c *commandAttempts) addSteps(command string) {
	parsed := shellStepList{functions: map[string]bool{}, variables: map[string]string{}, all: true}
	parsed.parse(command, 0)
	if len(parsed.steps) == 0 {
		parsed.steps = []string{ShellProgram(command)}
	}
	// A generated script may contain thousands of distinct steps. Keep
	// only their last occurrences in one pass, preserving execution order.
	joined := append(c.steps, parsed.steps...)
	seen := make(map[string]bool)
	start := len(joined)
	for i := len(joined) - 1; i >= 0; i-- {
		step := joined[i]
		if !seen[step] {
			seen[step] = true
			start--
			joined[start] = step
		}
	}
	c.steps = joined[start:]
}

func (c commandAttempts) batchRow() commandRow {
	var row commandRow
	verb := "Ran"
	if c.running {
		verb = "Running"
	}
	for i := max(0, len(c.steps)-3); i < len(c.steps); i++ {
		summary := strings.Join(c.steps[i:], ", ")
		if i > 0 {
			summary = fmt.Sprintf("+%d, %s", i, summary)
		}
		phrase := fmt.Sprintf("%s %s · %d calls", verb, summary, c.runs)
		if row.phrase == "" {
			row.phrase = phrase
		} else {
			row.shorter = append(row.shorter, phrase)
		}
	}
	return row
}

func (c *commandAttempts) extendBatch(command string) bool {
	if c.hadFailure || c.corrected || len(c.steps) == 0 && (c.runs != 1 || command == c.source) {
		return false
	}
	if len(c.steps) == 0 {
		c.addSteps(c.source)
	}
	c.addSteps(command)
	c.runs++
	return true
}

// Preview the next step without committing it. A failure gets a separate
// row and must leave the preceding successful steps intact.
func (t *Terminal) previewCommandBatch(run workspace.ShellRun) {
	g := &t.group
	if t.viewerOpen || !g.published {
		return
	}
	if run.Action == "interact" && run.Chars == "" {
		if job, ok := g.jobs[run.SessionID]; ok && job.state == "running" {
			t.previewRow(job.index, fmt.Sprintf("Waiting for %s · %d calls", g.shellName(run), job.calls+1))
		}
		return
	}
	if run.Action != "run" || run.Command == "" {
		return
	}
	next := g.command
	next.steps = slices.Clone(next.steps)
	if !next.extendBatch(run.Command) {
		return
	}
	next.running = true
	index := len(g.rows) - 1
	prior, ok := g.batches[index]
	if g.batches == nil {
		g.batches = map[int]commandAttempts{}
	}
	g.batches[index] = next
	ran, mark := g.ran, g.results.mark
	g.ran, g.results.mark = false, ""
	t.previewRow(index, next.batchRow().phrase)
	g.ran, g.results.mark = ran, mark
	if ok {
		g.batches[index] = prior
	} else {
		delete(g.batches, index)
	}
}

func (g *toolGroup) hasWaitingCheck() bool {
	for _, job := range g.jobs {
		if job.waiting {
			return true
		}
	}
	return false
}

func (g *toolGroup) finishChecks() {
	for id, job := range g.jobs {
		if job.waiting {
			g.rows[job.index] = strings.Replace(g.rows[job.index], "Waiting for ", "Waited for ", 1)
			if layout, ok := g.diagnostics[job.index]; ok {
				layout.phrase = strings.Replace(layout.phrase, "Waiting for ", "Waited for ", 1)
				g.diagnostics[job.index] = layout
			}
			job.waiting = false
			g.jobs[id] = job
		}
	}
}
