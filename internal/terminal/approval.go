package terminal

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"gx/internal/agent"
	"gx/internal/model"
	"gx/internal/syntax"
)

type approvalChoice struct {
	label, answer string
}

type mcpReview struct {
	name, target, reason, arguments, agentName string
}

type approvalMenu struct {
	choices      []approvalChoice
	selected     int
	review       *fileReview
	command      *commandReview
	mcp          *mcpReview
	setFeedback  func(string)
	drafts       map[string]*composer
	editing      bool
	typedChoice  string
	beforeTyping int
}

func newApprovalMenu(scope string) *approvalMenu {
	choices := []approvalChoice{{"Yes", "yes"}}
	if scope != "" {
		choices = append(choices, approvalChoice{statusLine("Yes, for this session: "+scope, 160), "session"})
	}
	choices = append(choices, approvalChoice{"No", "no"})
	return &approvalMenu{choices: choices, selected: len(choices) - 1}
}

func toolApprovalMenu(p agent.ApprovalPrompt) *approvalMenu {
	menu := newApprovalMenu(p.SessionScope)
	menu.setFeedback = p.SetFeedback
	if p.MCPCall {
		var compact bytes.Buffer
		args := p.Call.Arguments
		if json.Compact(&compact, []byte(args)) == nil {
			args = compact.String()
		}
		const maxPreview = 4096
		menu.mcp = &mcpReview{
			name:      model.SafeCallText(p.Call.Name, maxPreview),
			target:    model.SafeCallText(strings.TrimPrefix(p.Label, p.Call.Name+" "), maxPreview),
			reason:    model.SafeCallText(p.Explanation, maxPreview),
			arguments: model.SafeCallText(args, maxPreview),
			agentName: model.SafeCallText(p.AgentName, 160),
		}
		menu.choices[0].label = "Allow once"
		if p.SessionScope != "" {
			menu.choices[1].label = "Allow this MCP tool for this session"
		}
		menu.choices[len(menu.choices)-1].label = "Deny"
		return menu
	}
	if p.Call.Name == "shell" {
		menu.command = newCommandReview(p)
		if menu.command != nil {
			menu.selected = 0
			if p.SessionScope != "" {
				menu.choices[1].label = "Yes, and don't ask again for this exact command"
			}
		}
	}
	if p.Call.Name != "write_file" && p.Call.Name != "edit_file" {
		return menu
	}
	if review := p.FileReview; review != nil {
		menu.selected = 0
		operation := "Write"
		if p.Call.Name == "edit_file" {
			operation = "Edit"
		}
		menu.review = &fileReview{
			reason:   reviewText(strings.TrimSuffix(p.Explanation, "\n"+review.Question)),
			patch:    review.Patch,
			question: review.Question,
			reveal:   p.RevealOnly,
		}
		added, removed := review.Added, review.Removed
		if edit := review.Edit; edit != nil && edit.Before != edit.After {
			added, removed = menu.review.setSource(*edit)
		}
		menu.review.label = fmt.Sprintf("%s · +%d  -%d · %s", operation, added, removed, reviewText(review.Path))
	}
	verb, refusal := "Apply", "Don't apply"
	if p.RevealOnly {
		verb, refusal = "Reveal", "Don't reveal"
	}
	menu.choices[0].label = verb + " once"
	if p.SessionScope != "" {
		menu.choices[1].label = statusLine(verb+" + allow "+p.SessionScope+" for this session", 160)
	}
	menu.choices[len(menu.choices)-1].label = refusal
	return menu
}

// Keep gx's typed answers local to the decision. Ordinary typing never
// enters the prompt composer or prevents Tab from opening the amendment.
func (m *approvalMenu) decisionKey(ev inputEvent) (consume bool) {
	if ev.pasted {
		return true
	}
	if ev.key == 3 {
		m.drafts = nil
		m.editing = false
		m.typedChoice = ""
		m.selected = len(m.choices) - 1
		return false
	}
	if ev.key == '\n' {
		return true
	}
	if m.editing || ev.submit || ev.key == 0 {
		return false
	}
	switch ev.key {
	case '\r':
		invalid := m.typedChoice != "" && m.match(m.typedChoice) < 0
		m.typedChoice = ""
		return invalid
	case '1', '2', '3':
		m.typedChoice = ""
		return int(ev.key-'1') >= len(m.choices)
	case up, down, left, right, wordLeft, wordRight, '\t':
		m.typedChoice = ""
		return false
	case 8, 127, 21:
		if m.typedChoice != "" {
			m.selected = m.beforeTyping
			m.typedChoice = ""
		}
		return true
	}
	if ev.key < 32 || ev.key > 0x10ffff {
		return false
	}
	if m.typedChoice == "" {
		m.beforeTyping = m.selected
	}
	candidate := m.typedChoice + strings.ToLower(string(ev.key))
	if strings.HasPrefix("yes", candidate) || strings.HasPrefix("no", candidate) || len(m.choices) == 3 && strings.HasPrefix("session", candidate) {
		m.typedChoice = candidate
	} else {
		// Never interpret a suffix of an unrelated word as an answer.
		m.typedChoice = "?"
	}
	m.selected = m.beforeTyping
	if i := m.match(m.typedChoice); i >= 0 {
		m.selected = i
	}
	return true
}

func (m *approvalMenu) moveChoice(k key) bool {
	switch k {
	case left, wordLeft, right, wordRight:
		if m.review == nil && m.command == nil && m.setFeedback == nil {
			return false
		}
	case up, down:
	default:
		return false
	}
	delta := 1
	if k == up || k == left || k == wordLeft {
		delta = -1
	}
	m.selected = wrapSelection(m.selected, delta, len(m.choices))
	return true
}

func (m *approvalMenu) match(text string) int {
	switch strings.ToLower(strings.TrimSpace(text)) {
	case "y", "yes":
		return 0
	case "n", "no":
		return len(m.choices) - 1
	case "session":
		if len(m.choices) == 3 {
			return 1
		}
	}
	for i := range m.choices {
		if text == strconv.Itoa(i+1) {
			return i
		}
	}
	return -1
}

func (m *approvalMenu) answer(text string) string {
	if text == "" {
		return m.choices[m.selected].answer
	}
	if i := m.match(text); i >= 0 {
		return m.choices[i].answer
	}
	return text
}

func (t *Terminal) paintMCPReview(m *approvalMenu, width, height int, typed, heading string, palette syntax.Palette) {
	controls := m.rows(width, height, typed, palette)
	rows := m.mcp.previewRows(width, height-len(controls), heading)
	rows = append(rows, controls...)
	_ = t.writePanel("\x1b[H\x1b[2J" + strings.Join(rows, "\r\n"))
}

// Reserve the action line before adding explanatory text. A short window
// should still identify the tool and show the arguments being authorized.
func (r *mcpReview) previewRows(width, room int, heading string) []string {
	if room < 1 || width < 1 {
		return nil
	}
	if heading == "" && r.agentName != "" {
		heading = "Approval for " + r.agentName
	}
	prefix := "  " + r.name + " · "
	if width >= blockWidth(prefix+"Arguments for this request: ")+16 {
		prefix += "Arguments for this request: "
	}
	action := prefix + r.arguments
	rows := []string{}
	if heading != "" && room >= 2 {
		rows = append(rows, heading)
	}
	available := room - len(rows)
	if available >= 4 {
		rows = append(rows, "MCP tool · "+r.name)
	}
	if available >= 3 {
		rows = append(rows, "Allow this MCP tool call?")
	}
	if available >= 5 {
		reason := r.reason
		if reason == "" || reason == "Approval requested in ask mode" {
			reason = "This MCP tool needs approval before gx can send the request."
		}
		rows = append(rows, reason)
	}
	if available >= 2 {
		rows = append(rows, r.target)
	}
	rows = append(rows, action)
	for i, line := range rows {
		rows[i] = resumeCell(line, width)
	}
	return rows
}

func (m *approvalMenu) rows(width, height int, typed string, palette syntax.Palette) []string {
	selected := m.selected
	if typed != "" {
		selected = m.match(typed)
	}
	n := min(len(m.choices), max(0, height))
	start := max(0, selected-n+1)
	var rows []string
	for i := start; i < start+n; i++ {
		marker, slot := "  ", "dim"
		if i == selected {
			marker, slot = "❯ ", "tag"
		}
		prefix := fmt.Sprintf("%s[%d] ", marker, i+1)
		line, active := m.feedbackRow(i, prefix, width)
		if !active {
			line = clipPanelText(prefix+m.choiceLabel(i, width-6), width)
		}
		rows = append(rows, palette.Paint(slot, line))
	}
	if len(rows) < height {
		rows = append(rows, palette.Paint("dim", m.decisionHint(width, false)))
	}
	return rows
}

// File approvals open at the end of the proposed diff. Distance from the
// tail stays zero until the user scrolls, including when the window resizes.
type fileReview struct {
	runs                           []reviewRun
	run, number                    int
	label, reason, patch, question string
	reveal                         bool
	width, height, fromEnd         int
	patchEnd, hunkStart, historyAt int
	rows                           []reviewRow
	styles                         reviewStyles
	history                        []transcriptEntry
	observed, ready                bool
}

func (r *fileReview) scroll(k key) bool {
	switch k {
	case wheelUp:
		r.fromEnd += 3
	case wheelDown:
		r.fromEnd -= 3
	case pageUp:
		r.fromEnd += max(1, r.height)
	case pageDown:
		r.fromEnd -= max(1, r.height)
	default:
		return false
	}
	r.fromEnd = max(0, r.fromEnd)
	return true
}

type reviewRow struct {
	text    string
	changed bool
}

// Keep the newest visual row first so the initial frame needs only the tail
// of a large diff. Scrolling extends the cache into earlier changes and turns.
func (r *fileReview) loadRows(width, needed int, palette syntax.Palette) {
	styles := fileReviewStyles(palette)
	if r.width != width || r.styles != styles {
		r.styles = styles
		r.rows = nil
		r.width, r.patchEnd, r.historyAt = width, len(strings.TrimSuffix(r.patch, "\n")), len(r.history)
		if len(r.runs) > 0 {
			r.run = len(r.runs) - 1
			r.number = r.runs[r.run].last
		} else {
			r.hunkStart = strings.Index(r.patch, "\n@@ ")
		}
	}
	for len(r.rows) < needed && (r.patchEnd >= 0 || r.historyAt > 0) {
		var wrapped []string
		changed := false
		if r.patchEnd >= 0 {
			start := strings.LastIndexByte(r.patch[:r.patchEnd], '\n') + 1
			line := r.patch[start:r.patchEnd]
			r.patchEnd = start - 1
			if len(r.runs) > 0 {
				changed = line[0] == '+' || line[0] == '-'
				wrapped = r.numberedRows(start, line)
			} else {
				changed = r.reveal || strings.HasPrefix(line, "Created empty file ") || (r.hunkStart >= 0 && start > r.hunkStart && (strings.HasPrefix(line, "+") || strings.HasPrefix(line, "-")))
				text := clean(line)
				if changed && r.hunkStart >= 0 && start > r.hunkStart && len(text) > 0 && (text[0] == '+' || text[0] == '-') {
					style := styles.added
					if text[0] == '-' {
						style = styles.removed
					}
					text = style.paint(r.patch, start, text)
				}
				wrapped = wrapRows(text, width)
			}
		} else {
			r.historyAt--
			wrapped = r.history[r.historyAt].wrap(width, true)
		}
		for i := len(wrapped) - 1; i >= 0; i-- {
			r.rows = append(r.rows, reviewRow{wrapped[i], changed})
		}
	}
}

func (t *Terminal) paintFileReview(m *approvalMenu, width, height int, typed, heading string, palette syntax.Palette) {
	r := m.review
	r.height = height
	r.ready = false
	if height < 8 {
		compact := m.rows(width, min(height, len(m.choices)), typed, palette)
		if len(compact) < height {
			compact = append(compact, clipPanelText("Enlarge terminal to review · Esc cancel", width))
		}
		_ = t.writePanel("\x1b[H\x1b[2J" + strings.Join(compact, "\r\n"))
		return
	}
	controls := wrapRows(heading, width)
	controls = append(controls, wrapRows(r.label, width)...)
	if height > 10 && r.reason != "" {
		controls = append(controls, wrapRows(r.reason, width)...)
	}
	controls = append(controls, wrapRows(r.question, width)...)
	if typed != "" {
		controls = append(controls, clipPanelText("> "+typed, width))
	}
	selected := m.selected
	if typed != "" {
		selected = m.match(typed)
	}
	for i := range m.choices {
		marker, slot := "  ", "dim"
		if i == selected {
			marker, slot = "❯ ", "tag"
		}
		prefix := fmt.Sprintf("%s%d  ", marker, i+1)
		if line, active := m.feedbackRow(i, prefix, width); active {
			controls = append(controls, palette.Paint(slot, line))
			continue
		}
		for _, row := range wrapRows(prefix+m.choiceLabel(i, width-6), width) {
			controls = append(controls, palette.Paint(slot, row))
		}
	}
	choiceCount := len(controls)
	controls = append(controls, palette.Paint("dim", m.decisionHint(width, true)))
	r.loadRows(width, max(0, height+r.fromEnd-len(controls)), palette)
	choicesEnd := len(r.rows) + choiceCount
	total := len(r.rows) + len(controls)
	r.fromEnd = min(r.fromEnd, max(0, total-height))
	end := total - r.fromEnd
	start := max(0, end-height)
	visible := make([]string, 0, height)
	changedVisible := false
	for i := start; i < min(end, len(r.rows)); i++ {
		row := r.rows[len(r.rows)-1-i]
		visible = append(visible, row.text)
		changedVisible = changedVisible || row.changed
	}
	if end > len(r.rows) {
		visible = append(visible, controls[max(0, start-len(r.rows)):end-len(r.rows)]...)
	}
	if t.writePanel("\x1b[H\x1b[2J"+strings.Join(visible, "\r\n")) != nil {
		return
	}
	r.observed = r.observed || changedVisible
	r.ready = r.observed && start <= len(r.rows) && end >= choicesEnd
}

func (t *Terminal) drawApprovalScreen(c *composer) {
	m := c.approval
	if !t.approvalScreenOpen {
		t.openTranscript()
		t.approvalScreenOpen = true
		if m.review != nil && m.review.history == nil && t.Agent != nil {
			_, msgs, ops := t.Agent.Session.TranscriptSince(0)
			m.review.history = transcriptEntries(msgs, ops)
		}
	}
	w, h, err := t.size()
	if err != nil {
		w, h = 80, 24
	}
	if m.mcp != nil {
		t.paintMCPReview(m, max(1, w), max(1, h), string(c.text), "", t.currentPalette(t.colorEnabled()))
		return
	}
	if m.command != nil {
		t.paintCommandReview(m, max(1, w), max(1, h), string(c.text), m.command.title, t.currentPalette(t.colorEnabled()))
		return
	}
	t.paintFileReview(m, max(1, w), max(1, h), string(c.text), "Permission needed · Review change", t.currentPalette(t.colorEnabled()))
}

func (r *fileReview) canConfirm(t *Terminal) bool {
	w, h, err := t.size()
	return r.ready && err == nil && w == r.width && h == r.height
}

// Drop less important shortcuts before losing the confirmation and cancel keys.
func (m *approvalMenu) decisionHint(width int, scroll bool) string {
	keys := fmt.Sprintf("1–%d choose", len(m.choices))
	navigation := "↑↓ or Tab options"
	if m.setFeedback != nil && m.choices[m.selected].answer != "session" {
		navigation = "↑↓ options · Tab amend"
	}
	wheel := ""
	if scroll {
		wheel = "wheel scroll · "
	}
	const confirm = "Enter confirm · Esc cancel"
	for _, hint := range []string{
		keys + " now · " + navigation + " · " + wheel + confirm,
		keys + " now · ↑↓ options · " + wheel + confirm,
		keys + " · " + wheel + confirm,
		keys + " · " + confirm,
		confirm,
		"Enter · Esc",
	} {
		if blockWidth(hint) <= width {
			return hint
		}
	}
	return clipPanelText("Esc cancel", width)
}
