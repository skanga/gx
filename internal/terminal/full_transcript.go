package terminal

import (
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"gx/internal/localtime"
	"gx/internal/model"
	"gx/internal/monitor"
	"gx/internal/session"
	"gx/internal/syntax"
	"gx/internal/workspace"
)

func callDuration(ms int64) string {
	if ms < 60000 {
		return fmt.Sprintf("%d.%d s", ms/1000, ms%1000/100)
	}
	if ms < 3600000 {
		return fmt.Sprintf("%dm %ds", ms/60000, ms/1000%60)
	}
	return fmt.Sprintf("%dh %dm", ms/3600000, ms/60000%60)
}

func tokenCount(n int64) string {
	digits := strconv.FormatInt(n, 10)
	for i := len(digits) - 3; i > 0 && digits[i-1] != '-'; i -= 3 {
		digits = digits[:i] + "," + digits[i:]
	}
	return digits
}

func transcriptClock(atMS, previousMS int64) string {
	if at, ok := localtime.Read(atMS); ok && atMS > 0 {
		layout := "15:04:05"
		if before, ok := localtime.Read(previousMS); ok && previousMS > 0 {
			if before.Year() != at.Year() || before.YearDay() != at.YearDay() {
				layout = "Jan 2 15:04:05"
			}
		}
		return at.Format(layout) + " · "
	}
	return ""
}

func compactTokenCount(n uint64) string {
	if n < 1000 {
		return strconv.FormatUint(n, 10)
	}
	whole, tenth := n/1000, n%1000/100
	if whole < 10 && tenth > 0 {
		return fmt.Sprintf("%d.%dk", whole, tenth)
	}
	return fmt.Sprintf("%dk", whole)
}

func turnTotalLine(summary model.TurnSummary, previousMS int64) string {
	return "Turn · " + transcriptClock(summary.CompletedMS, previousMS) + turnDurationAndTokens(summary)
}

func turnDurationAndTokens(summary model.TurnSummary) string {
	seconds := max(0, summary.DurationMS) / 1000
	var duration string
	switch {
	case seconds < 60:
		duration = fmt.Sprintf("%ds", seconds)
	case seconds < 3600:
		duration = fmt.Sprintf("%dm %ds", seconds/60, seconds%60)
	default:
		duration = fmt.Sprintf("%dh %02dm", seconds/3600, seconds%3600/60)
	}
	line := duration
	if summary.Input != 0 || summary.Output != 0 {
		line += fmt.Sprintf(" (↑%s ↓%s)", compactTokenCount(summary.Input), compactTokenCount(summary.Output))
	}
	return line
}

func callLine(r model.CallRecord, previousMS int64) string {
	var line strings.Builder
	if r.Outcome == "failed" && r.NextTry == 0 {
		line.WriteString("Error · ")
	}
	line.WriteString(transcriptClock(r.AtMS, previousMS))
	name := r.Model[strings.LastIndexByte(r.Model, '/')+1:]
	if r.ServedModel != "" {
		name += " via " + r.ServedModel
	}
	id := r.GenerationID
	if id == "" {
		id = "no gen ID returned"
	}
	if r.Outcome == "failed" {
		failure := strings.ReplaceAll(r.Failure, "_", " ")
		if failure == "" {
			failure = "request failed"
		}
		line.WriteString(failure)
		if r.NextTry > 0 {
			fmt.Fprintf(&line, " · retrying (try %d)", r.NextTry)
		}
		line.WriteString("\n" + r.Provider + " · " + name)
		if r.RetryAfter > 0 {
			fmt.Fprintf(&line, " · server asked to wait %d s", r.RetryAfter)
		}
		line.WriteString(" · " + id)
		return line.String()
	}
	line.WriteString(name + " · " + callDuration(r.ElapsedMS))
	if r.Input != nil {
		line.WriteString(" · in " + tokenCount(*r.Input))
	}
	if r.Output != nil {
		line.WriteString(" · out " + tokenCount(*r.Output))
	}
	if r.RecoveredOn > 0 {
		fmt.Fprintf(&line, " · recovered on try %d", r.RecoveredOn)
	}
	line.WriteString(" · " + id)
	if r.Outcome == "cancelled" {
		line.WriteString(" · cancelled")
	}
	if r.Purpose != "" && r.Purpose != "turn" {
		line.WriteString(" (" + r.Purpose + ")")
	}
	return line.String()
}

type transcriptEntry struct {
	answers     []model.QuestionAnswer
	skillSpans  []model.SkillSpan
	imageLabels []imageLabel
	userPrefix  string
	slot        string
	agentRange  [2]int
	text        string
	assistant   bool
	patch       bool
	metadata    bool
}

func (e transcriptEntry) equal(other transcriptEntry) bool {
	return slices.Equal(e.answers, other.answers) && e.text == other.text && e.userPrefix == other.userPrefix && e.slot == other.slot && e.agentRange == other.agentRange && e.assistant == other.assistant && e.patch == other.patch && e.metadata == other.metadata && slices.Equal(e.imageLabels, other.imageLabels) && slices.Equal(e.skillSpans, other.skillSpans)
}

func (e transcriptEntry) wrap(width int, complete bool) []string {
	if len(e.answers) > 0 {
		text := questionTranscript(e.answers, width, false, syntax.Palette{})
		return strings.Split(strings.TrimSuffix(text, "\n"), "\n")
	}
	text := e.userPrefix + clean(e.text)
	if e.assistant {
		var out strings.Builder
		md := NewMarkdownStream(&out, false, syntax.Palette{}, func() int { return width })
		md.Push(text)
		if complete {
			md.Finish()
		}
		text = "assistant> " + out.String()
	}
	var rows []string
	for i, line := range strings.Split(strings.TrimSuffix(text, "\n"), "\n") {
		if e.metadata {
			indent := "    "
			if width <= len(indent) {
				indent = ""
			}
			first := indent
			if i == 0 && width > 2 {
				first = "  "
			}
			b := blockWriter{width: width, continuation: indent, indent: len(indent)}
			b.writeCells(first + line)
			rows = append(rows, strings.Split(b.out.String(), "\n")...)
			continue
		}
		rows = append(rows, wrapRows(line, width)...)
	}
	return rows
}

func subagentMessageTarget(call model.Call) string {
	if call.Name != "subagent" {
		return ""
	}
	type request struct{ Action, Agent string }
	var args struct {
		request
		Request *request
	}
	if json.Unmarshal([]byte(call.Arguments), &args) != nil {
		return ""
	}
	if args.Request != nil {
		args.request = *args.Request
	}
	if args.Action != "message" {
		return ""
	}
	return args.Agent
}

func subagentMessageEntry(target, result string, started bool) transcriptEntry {
	before, after := "Messaged ", ""
	// Older fx sessions record creation only in receipts with new-child context.
	if started || strings.Contains(result, "starts with no history") {
		before = "Started "
	} else {
		var receipt struct{ Delivery string }
		if json.Unmarshal([]byte(result), &receipt) == nil {
			switch receipt.Delivery {
			case "queued", "applied":
				before = "Sent feedback to "
			case "not_applied":
				before, after = "Feedback to ", " not applied"
			}
		}
	}
	entry := transcriptEntry{text: before + clean(target) + after}
	if session.ValidChildName(target) {
		entry.agentRange = [2]int{len(before), len(before) + len(target)}
	}
	return entry
}

func (e transcriptEntry) agentLine(palette syntax.Palette) string {
	start, end := e.agentRange[0], e.agentRange[1]
	if end == 0 {
		return e.text
	}
	name := e.text[start:end]
	open, close := palette.AgentStyle(name)
	return e.text[:start] + open + name + close + e.text[end:]
}

func (t *Terminal) agentMessageLine(target, result string, started bool) string {
	entry := subagentMessageEntry(target, result, started)
	if t.themePalette != nil && t.colorEnabled() {
		return entry.agentLine(*t.themePalette)
	}
	return entry.text
}

func cancelledFXRow(op session.Operation) string {
	if op.Status != "cancelled" || op.Legacy == nil {
		return ""
	}
	name, args := op.Call.Name, op.Call.Arguments
	if name == "toolbox" {
		var nested struct {
			Run       string
			Arguments json.RawMessage
		}
		if json.Unmarshal([]byte(args), &nested) == nil {
			name, args = nested.Run, string(nested.Arguments)
		}
	}
	if op.Legacy.CancelledCommand {
		row := "Cancelled command"
		if cmd := shellRunForDisplay(args).Command; cmd != "" {
			row = "Cancelled " + cmd
		}
		if op.Legacy.ReplayFile != "" {
			row += "\nCaptured output: " + op.Legacy.Replay
		}
		return row
	}
	if name == "shell" || name == "run_command" || name == "ask_user_question" {
		return cancelledCommandNotice
	}
	if op.Legacy.CancelledWait {
		if op.Legacy.WaitedFor != "" {
			return "Cancelled wait for " + op.Legacy.WaitedFor
		}
		return "Cancelled wait"
	}
	return ""
}

func restoredInterruptionNotice(messages []model.Message, i int, op session.Operation) string {
	m := messages[i]
	if (m.TurnSummary != nil && m.TurnSummary.CancellationOrigin == "compaction") ||
		(i+1 < len(messages) && messages[i+1].Role == "steering") {
		return ""
	}
	if m.TranscriptInterruption == "Failed" {
		return "▪ Failed"
	}
	if m.TranscriptInterruption == "Cancelled" {
		if op.Status == "cancelled" || op.InterruptedBeforeResult() {
			return ""
		}
		return cancelledCommandNotice
	}
	if m.InterruptedReply != "" {
		return "[interrupted]"
	}
	return ""
}

func interruptedToolDetail(op session.Operation, interrupted bool) string {
	if interrupted {
		if row := cancelledFXRow(op); row != "" {
			return row
		}
	}
	if op.Call.Name == "shell" && op.Status == "cancelled" && op.Legacy == nil {
		run := shellRunForDisplay(op.Call.Arguments)
		var result struct {
			State, Output string
			FullOutput    string `json:"full_output_handle"`
			ReplayError   string `json:"replay_error"`
		}
		_ = json.Unmarshal([]byte(op.Result), &result)
		if cancelledShellRun(run, op.Status, op.Result, result.State) {
			return "Cancelled " + run.Command + cancelledOutputDetail(result.Output, result.FullOutput, result.ReplayError)
		}
	}
	return ""
}

func transcriptEntries(messages []model.Message, operations []session.Operation) []transcriptEntry {
	return transcriptEntriesAt(messages, operations, "")
}

func transcriptEntriesAt(messages []model.Message, operations []session.Operation, root string) []transcriptEntry {
	var entries []transcriptEntry
	add := func(s string) { entries = append(entries, transcriptEntry{text: s}) }
	assistant := func(text string) { entries = append(entries, transcriptEntry{text: text, assistant: true}) }
	ops := make(map[string]session.Operation, len(operations))
	outputDetails := make(map[string]string)
	for i, op := range operations {
		op.Call = workspace.CarriedTool(op.Call)
		if op.Call.Name == "read_tool_result" && op.Status == "completed" && reopenedID(op.Call) == "" {
			outputDetails[op.Call.ID] = savedOutputDetail(op.Call, operations[:i])
		}
		ops[op.Call.ID] = op
	}
	// Resolve only recorded question operations. Unrelated tool output
	// can contain the same JSON and must remain a normal tool result.
	questions := make(map[string]transcriptEntry)
	for _, m := range messages {
		if m.Role != "tool" {
			continue
		}
		op := ops[m.ToolCallID]
		if op.RecordedStoppedQuestion() {
			questions[m.ToolCallID] = transcriptEntry{text: stoppedQuestionRow, slot: "tool_stderr"}
			continue
		}
		if op.Call.Name != "ask_user_question" || op.Result != m.Content || op.DisplayError != "" {
			continue
		}
		if op.Status == "cancelled" || op.Status == "completed" && m.Content == model.QuestionCancelled {
			questions[m.ToolCallID] = transcriptEntry{text: "▪ Cancelled"}
		} else if op.Status == "completed" {
			if answers := model.DecodeQuestionAnswers(m.Content); answers != nil {
				questions[m.ToolCallID] = transcriptEntry{answers: answers}
			}
		}
	}
	var records []model.CallRecord
	var previousMS int64
	steps, steering := 0, 0
	flush := func(text string, settledReply bool, replay *model.GatewayReplay) {
		show := func() {
			if replay != nil && len(replay.Parts) > 0 {
				walkGatewayParts(replay.Parts, text, assistant, func(call model.Call, status string) {
					_, label := webSearchLabel(call, status)
					add("● " + label)
					for _, arg := range searchArguments(call) {
						add("  " + arg)
					}
				})
			} else if text != "" {
				assistant(text)
			}
		}
		n := 0
		below := -1
		for n < len(records) && records[n].AfterSteps <= steps && records[n].AfterSteering <= steering {
			if records[n].ShowedText {
				below = n
			}
			n++
			if settledReply && records[n-1].Purpose == "turn" && records[n-1].Outcome == "completed" {
				break
			}
		}
		if below < 0 && n > 0 && records[n-1].Outcome != "failed" {
			below = n - 1
		}
		for i, r := range records[:n] {
			if i == below {
				show()
			}
			entries = append(entries, transcriptEntry{text: callLine(r, previousMS), metadata: true})
			previousMS = r.AtMS
		}
		records = records[n:]
		if below < 0 {
			show()
		}
	}
	addInput := func(m model.Message) {
		entries = append(entries, transcriptInputEntry(m))
		if report := m.SkillLoad; report != nil {
			add(report.Summary)
			if report.Details != "" {
				add(strings.TrimSuffix(report.Details, "\n"))
			}
		}
	}
	for i, m := range messages {
		switch m.Role {
		case "user":
			flush("", false, nil)
			steps, steering, records = 0, 0, m.ModelCalls
			addInput(m)
		case "steering":
			flush("", false, nil)
			steering++
			addInput(m)
		case "assistant", model.SummaryRequestRole, model.StopContinuationRole:
			flush(m.Content, true, m.Gateway)
			for _, call := range m.Calls {
				if _, resolved := questions[call.ID]; !resolved && interruptedToolDetail(ops[call.ID], m.InterruptedTool) == "" {
					op := ops[call.ID]
					if fetch := workspace.CarriedTool(call); fetch.Name == "web_fetch" {
						add(fetchTranscriptRow(fetch.Arguments, op.Status))
						continue
					}
					if op.Call.Name == "shell" && op.Status == "completed" {
						if run := shellRunForDisplay(op.Call.Arguments); run.Action == "run" && run.Command != "" {
							add("● Ran " + model.CommandSourceText(model.RedactDiagnostic(run.Command), root))
							continue
						}
					}
					add("[" + call.Name + "] " + call.Arguments)
				}
			}
			if len(m.Calls) > 0 {
				steps++
			}
		case "tool":
			if row, ok := questions[m.ToolCallID]; ok {
				entries = append(entries, row)
				break
			}
			op := ops[m.ToolCallID]
			if row := interruptedToolDetail(op, m.InterruptedTool); row != "" {
				add(row)
				break
			}
			if target := subagentMessageTarget(op.Call); target != "" && op.Status == "completed" {
				entries = append(entries, subagentMessageEntry(target, m.Content, op.SubagentStarted))
			}
			if op.Call.Name == "read_file" && op.Status == "completed" {
				var read readDisplayArgs
				if json.Unmarshal([]byte(op.Call.Arguments), &read) == nil && read.Path != "" {
					path := model.WorkspacePathText(read.Path, root)
					add("● Read " + model.SafeCallText(path, 4096) + readLineSuffix(read.Start, read.Count))
				}
			}
			if op.Status == "completed" && (op.Call.Name == "grep_files" || op.Call.Name == "glob_files" || op.Call.Name == "search") {
				var args struct{ Pattern, Query string }
				if json.Unmarshal([]byte(op.Call.Arguments), &args) == nil {
					if args.Pattern == "" {
						args.Pattern = args.Query
					}
					verb := "Searched"
					if op.Call.Name == "glob_files" {
						verb = "Matched"
					}
					if args.Pattern != "" {
						add("● " + verb + " " + model.SafeCallText(args.Pattern, 4096))
					}
				}
			}
			if detail := outputDetails[m.ToolCallID]; detail != "" {
				add(detail)
			}
			if id := reopenedID(op.Call); id != "" {
				if row := ReopenedRow(id, op.Status, op.OpenedRecord); row != "" {
					add(row + " (" + id + ")")
				}
			}
			if op.DisplayError != "" {
				m.Content = op.DisplayError
			}
			if op.Call.Name == "shell" {
				m.Content = model.WorkspacePathText(m.Content, root)
			}
			label := op.Call.Name
			if label == "" {
				label = m.ToolCallID
			}
			slot := "tool_stdout"
			if m.ToolFailed || opStatusFailed(op.Status) {
				slot = "tool_stderr"
				if op.Status != "" {
					label += " " + op.Status
				}
			}
			entries = append(entries, transcriptEntry{text: "[" + label + " result] " + m.Content, slot: slot})
			if action := op.TerminalActionLabel(); action != "" {
				add(action)
			}
			if process := op.CommandProcessLabel(); process != "" {
				add(process)
			}
			if op.Edit != nil {
				entries = append(entries, transcriptEntry{text: session.FormatEdit(*op.Edit), patch: true})
			} else if _, review := op.ImportedFileReview(); review != "" {
				entries = append(entries, transcriptEntry{text: review, patch: true})
			}
		}
		for _, im := range m.Images {
			add("[image] " + im.Name)
		}
		if (m.Role == "user" || m.Role == "steering") && m.SentAtMS > 0 {
			if at, ok := localtime.Read(m.SentAtMS); ok {
				stamp := at.Format("Jan 2 15:04:05")
				entries = append(entries, transcriptEntry{text: stamp, metadata: true})
				previousMS = m.SentAtMS
			}
		}
		if m.InterruptedReply != "" {
			flush(m.InterruptedReply, false, nil)
		}
		if notice := restoredInterruptionNotice(messages, i, ops[m.ToolCallID]); notice != "" {
			add(notice)
		}
		if summary := m.TurnSummary; summary != nil {
			flush("", false, nil)
			entries = append(entries, transcriptEntry{text: turnTotalLine(*summary, previousMS), metadata: true})
			previousMS = summary.CompletedMS
		}
	}
	flush("", false, nil)
	return entries
}

type transcriptPager struct {
	agents        *agentList
	messageMarker string
	messageFill   string
	palette       syntax.Palette
	revision      uint64
	entries       []transcriptEntry
	cache         map[int][]string
	top           transcriptPosition
	width, height int
	follow        bool
	color         bool
	lastFrame     string
	liveText      string
	liveRows      []string
}

type transcriptPosition struct {
	entry, row int
}

func (p *transcriptPager) rowsAt(index int) []string {
	if index == len(p.entries) {
		return p.liveRows
	}
	if rows := p.cache[index]; rows != nil {
		return rows
	}
	entry := p.entries[index]
	var rows []string
	if entry.agentRange[1] != 0 && p.color {
		rows = wrapRows(entry.agentLine(p.palette), p.width)
	} else if entry.patch && p.color {
		for _, line := range strings.Split(strings.TrimSuffix(paintPatch(entry.text, p.palette), "\n"), "\n") {
			rows = append(rows, wrapRows(line, p.width)...)
		}
	} else if entry.userPrefix != "" && p.messageMarker != "" {
		rows = userMessageRows(userPromptText(entry.text, entry.skillSpans, entry.imageLabels, p.palette, p.messageFill), p.messageMarker, p.messageFill, p.width)
	} else {
		rows = entry.wrap(p.width, true)
	}
	if entry.metadata && p.color {
		for i := range rows {
			rows[i] = "\x1b[2m" + rows[i] + "\x1b[0m"
		}
	}
	if entry.slot != "" && p.color {
		for i := range rows {
			rows[i] = p.palette.Paint(entry.slot, rows[i])
		}
	}
	p.cache[index] = rows
	return rows
}

// move crosses entry boundaries only as far as the requested screen rows.
func (p *transcriptPager) move(pos transcriptPosition, delta, lastEntry int) transcriptPosition {
	for delta < -pos.row && pos.entry > 0 {
		delta += pos.row + 1
		pos.entry--
		pos.row = len(p.rowsAt(pos.entry)) - 1
	}
	for delta > 0 && pos.entry < lastEntry {
		toNext := len(p.rowsAt(pos.entry)) - pos.row
		if delta < toNext {
			break
		}
		delta -= toNext
		pos.entry++
		pos.row = 0
	}
	pos.row = max(0, min(len(p.rowsAt(pos.entry))-1, pos.row+delta))
	return pos
}

func (p *transcriptPager) viewport(k key, body int) []string {
	lastEntry := len(p.entries)
	if len(p.liveRows) == 0 {
		lastEntry--
	}
	if lastEntry < 0 {
		p.top = transcriptPosition{}
		p.follow = true
		return nil
	}
	last := transcriptPosition{lastEntry, len(p.rowsAt(lastEntry)) - 1}
	tail := p.move(last, 1-body, lastEntry)
	if p.follow {
		p.top = tail
	} else {
		p.top.entry = min(p.top.entry, lastEntry)
		p.top.row = min(p.top.row, len(p.rowsAt(p.top.entry))-1)
	}
	switch k {
	case up, wheelUp:
		p.top = p.move(p.top, -3, lastEntry)
	case down, wheelDown:
		p.top = p.move(p.top, 3, lastEntry)
	case pageUp:
		p.top = p.move(p.top, -body, lastEntry)
	case pageDown:
		p.top = p.move(p.top, body, lastEntry)
	case home:
		p.top = transcriptPosition{}
	case end:
		p.top = tail
	}
	p.follow = p.top.entry > tail.entry || p.top.entry == tail.entry && p.top.row >= tail.row
	if p.follow {
		p.top = tail
	}
	rows := make([]string, 0, body)
	for i := p.top.entry; i <= lastEntry && len(rows) < body; i++ {
		part := p.rowsAt(i)
		if i == p.top.entry {
			part = part[p.top.row:]
		}
		rows = append(rows, part[:min(len(part), body-len(rows))]...)
	}
	return rows
}

func wrapRows(line string, width int) []string {
	b := blockWriter{width: width}
	b.writeCells(line)
	return strings.Split(b.out.String(), "\n")
}

func (p *transcriptPager) render(t *Terminal, k key) {
	w, h, err := t.size()
	if err != nil {
		w, h = 80, 24
	}
	w, h = max(1, w), max(1, h)
	title := "Full transcript"
	footer := []string{"↑/↓ scroll · PgUp/PgDn page · Ctrl+O or Esc close"}
	revision := p.revision
	var messages []model.Message
	var ops []session.Operation
	main := true
	if list := p.agents; list != nil {
		list.refresh(t)
		index := list.index(list.selected)
		row := list.rows[index].agent
		main = index == 0
		title = row.Name
		if list.showingApproval() {
			if strings.HasSuffix(p.lastFrame, "\x1b[?25h") {
				_ = t.writeControl("\x1b[?25l")
			}
			q := list.approval
			if cmd := q.approval.command; cmd != nil {
				if cmd.needsScreen(w, h) {
					t.paintCommandReview(q.approval, w, h, "", "Approval for "+title, p.palette)
					p.lastFrame = ""
				} else {
					rows := q.approval.inlineCommandRows(w, h, "", "Approval for "+title, p.palette)
					frame := "\x1b[H\x1b[2J" + strings.Join(rows, "\r\n")
					if frame != p.lastFrame {
						_ = t.writeControl(frame)
						p.lastFrame = frame
					}
				}
				return
			}
			if r := q.approval.review; r != nil {
				if r.history == nil {
					_, messages, operations, err := row.Transcript(nil)
					if err == nil {
						r.history = transcriptEntries(messages, operations)
					}
				}
				t.paintFileReview(q.approval, w, h, "", "Approval for "+title+" · Review change", p.palette)
				p.lastFrame = ""
				return
			}
			if q.approval.mcp != nil {
				t.paintMCPReview(q.approval, w, h, "", "Approval for "+title, p.palette)
				p.lastFrame = ""
				return
			}
			var rows []string
			for _, line := range strings.Split(clean(q.text), "\n") {
				rows = append(rows, wrapRows(line, w)...)
			}
			choices := q.approval.rows(w, min(5, max(1, h-2)), "", syntax.Palette{})
			available := max(1, h-1-len(choices))
			list.approvalOffset = min(list.approvalOffset, max(0, len(rows)-available))
			rows = rows[list.approvalOffset:min(len(rows), list.approvalOffset+available)]
			frame := "\x1b[H\x1b[2J" + clipPanelText("Approval for "+title, w) + "\r\n" + strings.Join(append(rows, choices...), "\r\n")
			if frame != p.lastFrame {
				_ = t.writeControl(frame)
				p.lastFrame = frame
			}
			return
		}
		if list.showingUsage() {
			lines, row, col := list.usage.rows(max(2, w), h)
			list.usage.paint(lines, p.color, p.palette)
			frame := "\x1b[?25l\x1b[H\x1b[2J" + strings.Join(lines[:min(h, len(lines))], "\r\n")
			if row > 0 && row < h {
				frame += fmt.Sprintf("\x1b[%d;%dH\x1b[?25h", row+1, col+1)
			}
			if frame != p.lastFrame {
				_ = t.writeControl(frame)
				p.lastFrame = frame
			}
			return
		}
		if menu := list.help; menu != nil && !list.browsing {
			lines, count, col := menu.rows(w, h)
			if p.color {
				paintPickerRows(lines[1:1+count], menu.selected-menu.first, p.palette)
			}
			frame := "\x1b[H\x1b[2J" + strings.Join(lines, "\r\n") + fmt.Sprintf("\x1b[%d;%dH\x1b[?25h", len(lines), col+1)
			if frame != p.lastFrame {
				_ = t.writeControl(frame)
				p.lastFrame = frame
			}
			return
		}
		working, _ := t.Agent.ChildScreenState(row.ID)
		if !main && !list.browsing {
			title = list.childTitle(row, working)
		}
		footer = list.footer(h, w, t.hiddenActivity(row.ID), working)
		if list.sourceID != row.ID {
			list.sourceID = row.ID
			list.generation = nil
			p.revision, revision = 0, 0
			p.entries, p.cache = nil, nil
			p.follow = true
		}
		if !main {
			info, msgs, operations, err := row.Transcript(list.generation)
			if err != nil {
				title += " · transcript unavailable"
				p.entries, p.cache = nil, nil
				list.generation = nil
			} else if list.generation != info {
				revision++
				messages, ops = msgs, operations
				list.generation = info
			}
		}
	}
	if main {
		revision, messages, ops = t.Agent.Session.TranscriptSince(p.revision)
	}
	body := max(1, h-1-len(footer))
	resized := w != p.width
	marker, fill := t.userMessageMarker(), t.userMessageFill()
	if resized || p.cache == nil || fill != p.messageFill || marker != p.messageMarker {
		p.messageMarker = marker
		p.messageFill = fill
		p.cache = make(map[int][]string)
		p.width = w
	}
	if revision != p.revision {
		root := ""
		if main {
			root = t.launchDirectory()
		}
		entries := transcriptEntriesAt(messages, ops, root)
		if main && len(t.ConfigWarnings) != 0 {
			warnings := make([]transcriptEntry, 0, len(t.ConfigWarnings)+len(entries))
			for _, issue := range t.ConfigWarnings {
				warnings = append(warnings, transcriptEntry{text: issue})
			}
			entries = append(warnings, entries...)
		}
		if main && t.instance != nil && t.instance.host.tape != nil {
			entries = append([]transcriptEntry{{text: t.instance.host.tape.notice}}, entries...)
		}
		for i := range p.cache {
			if i >= len(entries) || !entries[i].equal(p.entries[i]) {
				delete(p.cache, i)
			}
		}
		p.entries = entries
		p.revision = revision
	}
	t.mu.Lock()
	liveText := ""
	if live := t.activeReply; main && live != nil {
		liveText = live.source.String()
	}
	t.mu.Unlock()
	if liveText != p.liveText || resized {
		p.liveText = liveText
		p.liveRows = nil
		if liveText != "" {
			p.liveRows = (transcriptEntry{text: liveText, assistant: true}).wrap(w, false)
		}
	}
	var b strings.Builder
	b.WriteString("\x1b[?25l\x1b[H\x1b[2J")
	b.WriteString(wrapRows(title, w)[0])
	for _, s := range p.viewport(k, body) {
		if h > 1 {
			b.WriteString("\r\n")
			b.WriteString(s)
		}
	}
	if h > 2 {
		clipPanelLines(footer, w)
		if list := p.agents; list != nil && list.browsing && len(footer) > 3 && p.color {
			count := len(footer) - 3
			selected := list.matchIndex()
			start := max(0, min(selected-count/2, len(list.matches)-count))
			paintAgentRows(footer[2:2+count], list.matches[start:start+count], selected-start, p.palette)
		}
		for i, line := range footer {
			fmt.Fprintf(&b, "\x1b[%d;1H%s", h-len(footer)+1+i, line)
		}
		if list := p.agents; list != nil && !list.browsing {
			draft := list.draft()
			active := draftRowAt(draft.rows, draft.cursor)
			col := 3 + blockWidth(draft.rowSegment(draft.rows[active], draft.cursor, syntax.Palette{}))
			fmt.Fprintf(&b, "\x1b[%d;%dH\x1b[?25h", h-draft.visibleLast+active, min(col, w))
		}
	}
	frame := b.String()
	if frame != p.lastFrame || resized || p.height != h || k == 12 {
		_ = t.writeControl(frame)
		p.lastFrame = frame
	}
	p.width, p.height = w, h
}

const viewerInputOn = "\x1b[?25l\x1b[?1000h\x1b[?1006h"
const enterTranscriptScreen = "\x1b[?1049h" + viewerInputOn
const viewerInputOff = "\x1b[?1006l\x1b[?1000l\x1b[?25h"
const leaveTranscriptScreen = viewerInputOff + "\x1b[?1049l"

func (t *Terminal) enterViewer() string {
	if t.inlineAgents {
		return viewerInputOn
	}
	return enterTranscriptScreen
}

func (t *Terminal) leaveViewer() string {
	if t.inlineAgents {
		return viewerInputOff + "\x1b[H\x1b[2J"
	}
	return leaveTranscriptScreen
}

func (t *Terminal) openTranscript() { t.openViewer(false) }

func (t *Terminal) openViewer(inlineAgents bool) {
	t.hide()
	t.mu.Lock()
	defer t.mu.Unlock()
	t.flushGroupLocked()
	t.approvalScreenOpen = false
	if !t.viewerOpen {
		t.viewerOpen = true
		t.inlineAgents = inlineAgents
		t.resumeWrites.alternateScreen(true)
		fmt.Fprint(t.Out, t.enterViewer())
	}
}

func (t *Terminal) closeTranscript() {
	t.mu.Lock()
	defer t.mu.Unlock()
	if !t.viewerOpen {
		return
	}
	t.flushGroupLocked()
	t.viewerOpen = false
	t.approvalScreenOpen = false
	fmt.Fprint(t.Out, t.leaveViewer())
	t.resumeWrites.alternateScreen(false)
	if t.inlineAgents {
		t.inlineAgents = false
		// The agent view replaced the visible rows. Rebuild main from
		// the display log, including output received during the switch.
		if w, h, err := t.size(); err == nil && w > 0 && h >= 2 {
			t.frame, t.frameAbove, t.lineOpen = "", 0, false
			t.display.painted, t.display.next = "", len(t.display.entries)
			t.repaintTranscriptLocked(w, h, 1, nil)
			t.viewerOutput.Reset()
			t.viewerThemeChanged = false
			return
		}
	}
	t.printLocked(t.viewerOutput.String())
	t.viewerOutput.Reset()
	if t.viewerThemeChanged {
		t.viewerThemeChanged = false
		t.repaintThemeLocked()
	}
}

func transcriptPrompt(m model.Message) string {
	if m.ParentFeedbackID != "" {
		return "parent> "
	}
	if m.ChildMail {
		return "subagent> "
	}
	return m.Role + "> "
}

// fx journals mark monitor events as child-authored input. The author check
// keeps a pasted frame in the user's own transcript row.
func monitorMessage(m model.Message) (label, body string, ok bool) {
	if !m.ChildMail || m.ParentFeedbackID != "" {
		return "", "", false
	}
	raw, found := strings.CutPrefix(m.Content, monitor.Header)
	if !found {
		return "", "", false
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal([]byte(raw), &fields) != nil || fields == nil {
		return "", "", false
	}
	for _, key := range []string{"agent", "outcome", "output", "message"} {
		value, exists := fields[key]
		if !exists {
			continue
		}
		var text string
		if value[0] != '"' || json.Unmarshal(value, &text) != nil {
			return "", "", false
		}
		switch key {
		case "agent":
			label = monitor.Label(text)
		case "message":
			body = text
		}
	}
	if label == "" {
		label = "a subagent"
	}
	return label, body, true
}

// The polling loop supplies only frames that gx generated. A restart frame
// keeps its full command list for the model and gets a short terminal notice.
func liveMonitorRow(frame string) string {
	var item struct {
		Agent, Message string
		ID             string `json:"child_id"`
	}
	if err := json.Unmarshal([]byte(strings.TrimPrefix(frame, monitor.Header)), &item); err != nil {
		return "monitor event"
	}
	if item.ID == "restart" {
		return "monitors ended when gx restarted; the agent can start them again"
	}
	row := "from " + monitor.Label(item.Agent)
	if preview := statusLine(item.Message, 120); preview != "" {
		row += " · " + preview
	}
	return row
}

// A delegated prompt is model output. Show its control bytes literally
// while retaining line breaks, indentation and joined emoji.
func delegatedText(text string) string {
	var b strings.Builder
	start := 0
	for i, r := range text {
		if r == '\n' || r == '\t' || !unicode.IsControl(r) {
			continue
		}
		b.WriteString(text[start:i])
		b.WriteString(model.SafeCallText(string(r), 8))
		start = i + utf8.RuneLen(r)
	}
	if start == 0 {
		return text
	}
	b.WriteString(text[start:])
	return b.String()
}

func transcriptInputEntry(m model.Message) transcriptEntry {
	if label, body, ok := monitorMessage(m); ok {
		return transcriptEntry{text: "from " + label + "\n" + body}
	}
	if m.ParentAuthored || m.ParentFeedbackID != "" {
		return transcriptEntry{userPrefix: transcriptPrompt(m), text: delegatedText(m.Content)}
	}
	return transcriptEntry{userPrefix: transcriptPrompt(m), text: m.Content, skillSpans: m.SkillSpans, imageLabels: imageLabels(m.Images)}
}
