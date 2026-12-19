package terminal

import (
	"cmp"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/rivo/uniseg"

	"gx/internal/agent"
	"gx/internal/model"
	"gx/internal/profile"
	"gx/internal/provider"
	"gx/internal/session"
	"gx/internal/syntax"
)

type agentListRow struct {
	agent  session.LiveAgent
	branch string
	cells  [5]string
}

type agentList struct {
	help             *commandHelp
	usage            *usagePanel
	history          *composer
	drafts           map[string]*composer
	approval         *question
	approvalOffset   int
	notice           string
	rows             []agentListRow
	selected, origin string
	mode             string
	browsing         bool
	armedID          string
	editKey          key
	closeError       string
	search           composer
	matches          []agentListRow
	labels           map[string]session.AgentDisplayLabels
	mainSeen         uint64
	sourceID         string
	generation       os.FileInfo

	interruptDeadline time.Time
}

func (l *agentList) refresh(t *Terminal) {
	s := t.Agent.Session
	client, _ := t.Agent.Provider.(*provider.Client)
	root := session.LiveAgent{ID: s.ID(), Name: "main", State: "idle"}
	if s.HasPendingTurn() {
		root.State = "working"
	}
	l.rows = []agentListRow{{agent: root}}
	children := s.AgentRoster()
	now := time.Now()
	if l.labels == nil {
		l.labels = make(map[string]session.AgentDisplayLabels)
	}
	if l.browsing {
		orderAgentBranches(children, func(child *session.LiveAgent) int64 {
			if state := t.Agent.RosterActivity(child.ID, now); state != "" {
				child.State = state
			}
			labels := child.DisplayLabels(l.labels[child.ID])
			l.labels[child.ID] = labels
			return labels.LastReplyMS
		})
	}
	l.addChildren(children, "")
	if l.index(l.selected) < 0 {
		l.help = nil
		l.closeUsage()
		l.selected = root.ID
	}
	if l.armedID != l.selected {
		l.armedID = ""
	}
	l.matches = l.rows
	query := foldAgentSearch(string(l.search.text))
	if !l.browsing {
		l.mode = t.Agent.PermissionMode()
		selected := l.rows[l.index(l.selected)].agent
		// A nested child follows the nearest ancestor with an explicit mode.
		for _, row := range l.rows[1:] {
			child := row.agent
			if child.ID == selected.ID || strings.HasPrefix(selected.Address, child.Address+"/") {
				labels := child.DisplayLabels(l.labels[child.ID])
				l.labels[child.ID] = labels
				l.mode = cmp.Or(t.Agent.ChildScreenMode(child.ID), labels.Mode, l.mode)
			}
		}
		return
	}
	l.matches = nil
	mainEffort := s.ReasoningEffort()
	for _, row := range l.rows {
		var labels session.AgentDisplayLabels
		if row.agent.ID == root.ID {
			labels.Title, labels.Profile = s.CurrentTitle(), s.AgentProfile().Name
		} else {
			labels = l.labels[row.agent.ID]
		}
		if query != "" {
			if !strings.Contains(foldAgentSearch(row.agent.Name), query) && !strings.Contains(foldAgentSearch(labels.Title), query) && !strings.Contains(foldAgentSearch(labels.Purpose), query) {
				continue
			}
			row.branch = ""
		}
		model := cmp.Or(row.agent.LiveModel, labels.Model, t.Model)
		effort := cmp.Or(labels.Effort, mainEffort)
		if client != nil {
			effort = client.DisplayEffort(model, effort)
		}
		if labels.Profile == "main" {
			labels.Profile = ""
		}
		state := row.agent.State
		if row.agent.ID == root.ID {
			state = cmp.Or(t.Agent.RosterActivity(root.ID, now), state)
		}
		state = agentDisplayState(state, labels.Outcome)
		row.cells = [5]string{row.branch + row.agent.Name, cmp.Or(labels.Title, labels.Purpose, "new session"), state, agentModelLabel(model, effort), labels.Profile}
		for i, value := range row.cells {
			row.cells[i] = strings.Join(strings.Fields(clean(value)), " ")
		}
		l.matches = append(l.matches, row)
	}
	if len(l.matches) > 0 && l.matchIndex() < 0 {
		l.selected = l.matches[0].agent.ID
	}
	ended := t.Agent.EndedTurns()
	if l.selected == root.ID || l.sourceID == root.ID {
		l.mainSeen = ended
	} else if ended != l.mainSeen && len(l.matches) > 0 && l.matches[0].agent.ID == root.ID && l.matches[0].cells[2] == "idle" {
		l.matches[0].cells[2] = "finished"
	}
}

func agentDisplayState(state, outcome string) string {
	if state == "idle" {
		switch outcome {
		case "failed", "lost":
			return "failed"
		case "cancelled", "interrupted":
			return "stopped"
		}
	}
	return state
}

func (l *agentList) tabTitle(main string) string {
	i := l.index(l.selected)
	if i <= 0 {
		return main
	}
	row := l.rows[i].agent
	labels := l.labels[row.ID]
	title := cmp.Or(labels.Title, labels.Purpose)
	if title == "" || title == row.Name {
		return row.Name
	}
	return row.Name + " · " + title
}

func (l *agentList) childTitle(row session.LiveAgent, working bool) string {
	labels := l.labels[row.ID]
	state := agentDisplayState(row.State, labels.Outcome)
	if working && state != "waiting" {
		state = "working"
	} else if state == "idle" && (labels.Outcome == "completed" || labels.LastReplyMS > 0) {
		state = "done"
	}
	title := row.Name + " · " + state
	if key := agentSwitchKey(l.draft(), false); key != "↓" {
		return title + " · " + key
	}
	return title + " ↓"
}

func agentModelLabel(model, effort string) string {
	model = model[strings.LastIndexByte(model, '/')+1:]
	if name, ok := strings.CutPrefix(model, "claude-"); ok {
		model = name
		family, version, found := strings.Cut(name, "-")
		if found && (family == "opus" || family == "sonnet" || family == "haiku") {
			model = family + " " + version
		}
	}
	if model != "" && effort != "" && effort != "auto" {
		model += " " + effort
	}
	return model
}

// Size columns across all matches so scrolling never shifts a column.
func agentColumnWidths(rows []agentListRow, width int) [5]int {
	var cols [5]int
	for _, row := range rows {
		for i, cell := range row.cells {
			cols[i] = max(cols[i], uniseg.StringWidth(cell))
		}
	}
	cols[0] = min(cols[0], 22)
	cols[2] = min(cols[2], 14)
	cols[3] = min(cols[3], 24)
	cols[4] = min(cols[4], 16)
	// Reserve the selection marker, two gaps, and the last terminal cell.
	room := max(0, width-7-cols[0]-cols[2])
	for _, i := range []int{4, 3} {
		need := min(cols[1], 14)
		for _, w := range cols[3:] {
			if w > 0 {
				need += w + 2
			}
		}
		if need > room {
			cols[i] = 0
		}
	}
	for _, w := range cols[3:] {
		if w > 0 {
			room -= w + 2
		}
	}
	cols[1] = min(cols[1], max(0, room))
	return cols
}

func (r agentListRow) line(cols [5]int, selected bool) string {
	marker := "  "
	if selected {
		marker = "› "
	}
	line := marker
	for i, width := range cols {
		if width == 0 {
			continue
		}
		cell := clipPanelText(r.cells[i], width)
		line += cell + strings.Repeat(" ", width-uniseg.StringWidth(cell)+2)
	}
	return strings.TrimRight(line, " ")
}

// Apply colors after clipping so style sequences cannot move the columns.
// The selection style owns the entire highlighted row.
func paintAgentRows(lines []string, rows []agentListRow, selected int, palette syntax.Palette) {
	dim, _ := palette.Style("dim", "", "")
	for i, line := range lines {
		if i == selected {
			continue
		}
		row := rows[i]
		name := row.agent.Name
		open, close := palette.AgentStyle(name)
		if open == "" || !strings.HasSuffix(row.cells[0], name) {
			continue
		}
		prefix := "  " + strings.TrimSuffix(row.cells[0], name)
		if !strings.HasPrefix(line, prefix) {
			continue
		}
		rest := line[len(prefix):]
		n := 0
		for n < len(name) && n < len(rest) && name[n] == rest[n] {
			n++
		}
		if n > 0 {
			lines[i] = prefix + open + rest[:n] + close + dim + rest[n:]
		}
	}
	paintPickerRows(lines, selected, palette)
}

func foldAgentSearch(s string) string {
	return strings.Map(func(r rune) rune {
		if r >= 'A' && r <= 'Z' {
			return r + 'a' - 'A'
		}
		return r
	}, s)
}

// Rank each branch by the most urgent agent anywhere below it. The parent's
// own state stays visible even when a descendant moves its branch forward.
func orderAgentBranches(children []session.LiveAgent, load func(*session.LiveAgent) int64) int {
	const (
		attention = iota
		working
		idle
	)
	best := idle
	if len(children) == 0 {
		return best
	}
	type priority struct {
		urgency int
		reply   int64
	}
	ranks := make(map[string]priority, len(children))
	for i := range children {
		child := &children[i]
		reply := load(child)
		rank := orderAgentBranches(child.Agents, load)
		switch {
		case child.State == "needs approval" || child.State == "has a question":
			rank = attention
		case child.State == "working" || strings.HasPrefix(child.State, "working "):
			rank = min(rank, working)
		}
		best = min(best, rank)
		ranks[child.ID] = priority{rank, reply}
	}
	slices.SortStableFunc(children, func(a, b session.LiveAgent) int {
		left, right := ranks[a.ID], ranks[b.ID]
		if left.urgency == idle && right.urgency == idle {
			return cmp.Compare(right.reply, left.reply)
		}
		return cmp.Compare(left.urgency, right.urgency)
	})
	return best
}

func (l *agentList) addChildren(children []session.LiveAgent, indent string) {
	for i, child := range children {
		branch, next := "├ ", "│ "
		if i == len(children)-1 {
			branch, next = "└ ", "  "
		}
		l.rows = append(l.rows, agentListRow{agent: child, branch: indent + branch})
		l.addChildren(child.Agents, indent+next)
	}
}

func (l *agentList) index(id string) int {
	return slices.IndexFunc(l.rows, func(row agentListRow) bool { return row.agent.ID == id })
}

func (l *agentList) draft() *composer {
	c := l.drafts[l.selected]
	if c == nil {
		c = new(composer)
		if l.history != nil {
			c.followHistory(l.history, 0)
		}
		l.drafts[l.selected] = c
	}
	return c
}

func (l *agentList) editChild(ev inputEvent, root, shortcut string) (*model.Message, bool) {
	if l.browsing || l.index(l.selected) <= 0 {
		return nil, false
	}
	c := l.draft()
	var notice string
	switch {
	case shortcut != "":
		return &model.Message{Content: shortcut}, true
	case !ev.pasted && ev.key == 16:
		return &model.Message{Content: "/model"}, true
	case !ev.pasted && ev.key == 20:
		return &model.Message{Content: "/effort"}, true
	case ev.pasted:
		start, end := c.selectedRange()
		c.autoSpaceCursor = 0
		if err := c.pasteWithImagePaths(root, ev.line); err != nil {
			notice = "Could not paste image: " + clean(err.Error())
		}
		if c.loadSkills != nil {
			c.pastedSkills(start, end)
		}
	case ev.key == insertNewline:
		c.edit(10)
	case ev.key == '\r':
		if c.draftKey(ev.key) == continueLine {
			c.edit(continueLine)
			break
		}
		if text := string(c.text); strings.Contains(text, ".") && !isSlashCommand(text) {
			if err := c.promoteTypedImagePaths(root); err != nil {
				l.notice = "Could not attach image: " + clean(err.Error())
				return nil, true
			}
		}
		prompt, images := c.projectDraft(nil)
		if strings.TrimSpace(prompt) == "" && len(c.childImages) == 0 {
			return nil, true
		}
		return &model.Message{Content: prompt, Images: slices.Concat(c.childImages, images), SkillSpans: c.skillSpans(prompt)}, true
	case ev.key == down && len(c.text) == 0 && c.index == len(c.history):
		l.browsing = true
		l.origin = l.selected
	case ev.key == 24 || ev.key == 27 || ev.key == 3 || ev.key == 15 || ev.key == pageUp || ev.key == pageDown || ev.key == wheelUp || ev.key == wheelDown:
		return nil, false
	default:
		c.edit(ev.key)
	}
	if !ev.pasted && c.loadSkills != nil {
		c.updateInline()
	}
	c.copyReplies = l.rows[l.index(l.selected)].agent.CopyReplies
	c.slash.update(c)
	l.notice = notice
	return nil, true
}

// A shortcut runs separately from the draft, even when it opens a picker.
func (l *agentList) childShortcut(action string) string {
	c := l.draft()
	l.notice = ""
	switch profile.ShortcutCommandRoute(action) {
	case profile.ShortcutPreview:
		if c.hasUnsentDraft() {
			l.notice = "Clear the draft to use this shortcut."
		} else {
			c.set(action)
		}
	case profile.ShortcutRun, profile.ShortcutCatalog:
		return action
	default:
		l.notice = "This command is unavailable from shortcuts."
	}
	return ""
}

// editHelp returns true when a selection should run through normal child input.
func (l *agentList) editHelp(ev inputEvent) bool {
	switch {
	case !ev.pasted && (ev.key == 3 || ev.key == 27):
		l.help = nil
	case !ev.pasted && (ev.key == '\r' || ev.key == '\n'):
		if l.help.overDraft {
			l.help = nil
			l.notice = "Help kept your draft. Open help with an empty composer to run a command."
			return false
		}
		if name, stage := l.help.selection(); name != "" {
			l.help = nil
			if stage {
				l.draft().set(name + " ")
				l.draft().slash.update(l.draft())
			} else {
				l.draft().set(name)
				return true
			}
		}
	default:
		l.help.edit(ev)
	}
	return false
}

// After child commands have run, keep other built-ins out of model input.
func (l *agentList) localSlashCommand(prompt string, skill func(string) bool) bool {
	if isSlashCommand(prompt) {
		l.notice = firstCommand(prompt) + " works on main's screen. Press Ctrl+X and pick main to go back."
	} else if routeSlashCommand(prompt, false) && !skill(strings.TrimSpace(prompt)) {
		l.notice = "Unknown command. Try /help."
	} else {
		return false
	}
	l.draft().clear()
	return true
}

// Permission commands are handled on the selected screen before model input.
func (l *agentList) permissionCommand(prompt string, change func(string, bool, bool)) bool {
	fields := strings.Fields(prompt)
	if len(fields) == 0 || (fields[0] != "/permissions" && fields[0] != "/mode") {
		return false
	}
	if len(fields) == 1 {
		l.notice = "Permission mode: " + l.mode
		return true
	}
	save := fields[0] == "/permissions"
	mode := strings.ToLower(fields[1])
	reset := save && mode == "reset"
	if reset {
		mode = "ask"
	}
	if mode == "yolo" {
		mode = "full-access"
	}
	if len(fields) != 2 || !profile.ValidMode(mode) {
		l.notice = "Choose ask, auto or full-access."
		return true
	}
	change(mode, save, reset)
	return true
}

func (l *agentList) closeUsage() {
	if l.usage != nil {
		l.usage.close()
		l.usage = nil
	}
}

func (l *agentList) showingUsage() bool {
	return l.usage != nil && l.usage.open && !l.browsing
}

func (l *agentList) showingApproval() bool {
	return l.approval != nil && !l.browsing && l.approval.childID == l.selected
}

func (l *agentList) approvalInput(k key, t *Terminal) (string, bool) {
	m := l.approval.approval
	if (m.fullScreen(t) && m.scroll(k)) || (m.hasReview() && m.moveChoice(k)) {
		return "", false
	}
	switch k {
	case up:
		m.selected = max(0, m.selected-1)
	case down:
		m.selected = min(len(m.choices)-1, m.selected+1)
	case 'y', 'Y':
		m.selected = 0
	case 'n', 'N':
		m.selected = len(m.choices) - 1
	case pageDown:
		l.approvalOffset += 5
	case pageUp:
		l.approvalOffset = max(0, l.approvalOffset-5)
	case '\r':
		answer := m.answer("")
		if m.review != nil && answer != "no" && !m.review.canConfirm(t) {
			return "", false
		}
		m.submitFeedback(answer)
		return answer, true
	case 27, 3:
		return "no", true
	}
	return "", false
}

func (l *agentList) matchIndex() int {
	return slices.IndexFunc(l.matches, func(row agentListRow) bool { return row.agent.ID == l.selected })
}

// A held delete key may empty the query. It must be released and followed
// by another key before it can arm a close.
func (l *agentList) closeKey(k key, closeChild func(session.LiveAgent) error) bool {
	if !l.browsing {
		return false
	}
	if k == 8 {
		k = 127
	}
	if k != l.editKey {
		l.editKey = 0
	}
	l.closeError = ""
	if k != del && k != 127 {
		l.armedID = ""
		return false
	}
	if len(l.search.text) != 0 {
		l.editKey = k
		l.armedID = ""
		return false
	}
	index := l.index(l.selected)
	if l.editKey == k || index <= 0 {
		return true
	}
	if l.armedID != l.selected {
		l.armedID = l.selected
		return true
	}
	l.armedID = ""
	if err := closeChild(l.rows[index].agent); err != nil {
		l.closeError = clean(err.Error())
		return true
	}
	l.selected = l.rows[index-1].agent.ID
	return true
}

func (l *agentList) input(ev inputEvent) bool {
	k := ev.key
	if !l.browsing {
		switch k {
		case 24:
			l.browsing = true
			l.origin = l.selected
		case 27, 3, 15:
			return true
		}
		return false
	}
	i := l.matchIndex()
	switch k {
	case up, selectUp, 11, pageUp, selectPageUp:
		if i > 0 {
			step := min(-1, verticalDelta(k, ev.pageRows))
			l.selected = l.matches[max(0, i+step)].agent.ID
			return false
		}
		if i < 0 {
			return false
		}
		l.browsing = false
	case 27, 3, 24:
		if k == 27 && len(l.search.text) != 0 {
			l.search = composer{}
			return false
		}
		if l.index(l.origin) >= 0 {
			l.selected = l.origin
		}
		l.browsing = false
	case down, selectDown, '\n', pageDown, selectPageDown:
		if i+1 < len(l.matches) {
			step := max(1, verticalDelta(k, ev.pageRows))
			l.selected = l.matches[min(len(l.matches)-1, i+step)].agent.ID
		}
	case '\r':
		l.browsing = false
	case left, right, 8, 127, del:
		l.search.edit(k)
	default:
		if k >= 32 && k <= 0x10ffff {
			l.search.edit(k)
		}
	}
	if !l.browsing {
		l.search = composer{}
	}
	return !l.browsing && l.index(l.selected) <= 0
}

// Use the selected agent's saved preferences even when its worker is idle.
func (l *agentList) childModelStatus() string {
	labels := l.labels[l.selected]
	id := labels.Model
	if i := l.index(l.selected); i > 0 {
		id = cmp.Or(l.rows[i].agent.LiveModel, id)
	}
	if id == "" {
		return ""
	}
	if labels.Effort != "" && labels.Effort != "auto" {
		id += " · " + labels.Effort
	}
	switch labels.Speed {
	case "fast", "ultrafast":
		id += " · ⚡︎ " + labels.Speed
	}
	return strings.Join(strings.Fields(clean(id)), " ")
}

func (l *agentList) footer(height, width int, note agent.ActivityNote, working bool) []string {
	if !l.browsing {
		draft := l.draft()
		draft.layoutDraft(max(3, width), max(1, width-2))
		action := "Esc main"
		if working {
			action = "Esc twice to interrupt"
		}
		hint := withActivityNote(l.mode+" · PgUp/PgDn scroll · Ctrl+X agents · "+action, note, width)
		if time.Now().Before(l.interruptDeadline) {
			hint = "esc again to interrupt"
		}
		lines := []string{hint}
		if menu := draft.files.rows(width-1, min(8, height-4), syntax.Palette{}); len(menu) > 0 {
			lines = append(menu, lines...)
		} else if menu := draft.slash.rows(width-1, min(8, height-4), syntax.Palette{}, true); len(menu) > 0 {
			lines = append(menu, lines...)
		} else if menu := draft.inline.rows(width-1, min(8, max(0, height-6)), syntax.Palette{}); len(menu) > 0 {
			lines = append(menu, "↑↓ navigate · enter use · esc close")
		}
		if wait := subagentWaitLabel(note, agentSwitchKey(draft, false)); wait != "" {
			lines = append([]string{wait}, lines...)
		}
		if l.notice != "" {
			lines = append(wrapRows(l.notice, max(1, width-1)), lines...)
		}
		// Reserve space for the transcript and keep the active draft row visible.
		limit := max(1, height-2)
		if len(lines) >= limit {
			lines = lines[:limit-1]
		}
		count := min(len(draft.rows), limit-len(lines), draftPageRows(height))
		if status := l.childModelStatus(); status != "" && len(lines)+count < limit {
			lines = append(lines, clipPanelText(status, width))
		}
		for i, img := range draft.childImages {
			if len(lines)+count >= limit {
				break
			}
			lines = append(lines, fmt.Sprintf("[Image %d] %s", i+1, clean(img.Name)))
		}
		active := draftRowAt(draft.rows, draft.cursor)
		first := max(0, min(active-count/2, len(draft.rows)-count))
		draft.visibleFirst, draft.visibleLast = first, first+count-1
		for i := first; i <= draft.visibleLast; i++ {
			prefix := "  "
			if i == active {
				prefix = "> "
			}
			row := draft.rows[i]
			lines = append(lines, prefix+draft.rowSegment(row, row.end, syntax.Palette{}))
		}
		return lines
	}
	count := len(l.matches)
	limit := min(count, max(0, height-4))
	start := max(0, min(l.matchIndex()-limit/2, count-limit))
	query, _ := l.search.viewport(max(1, width-8))
	lines := []string{fmt.Sprintf("Agents %d", count), "Search: " + clean(query)}
	cols := agentColumnWidths(l.matches, width)
	for _, row := range l.matches[start : start+limit] {
		lines = append(lines, row.line(cols, row.agent.ID == l.selected))
	}
	if l.closeError != "" {
		return append(lines, l.closeError)
	}
	if l.armedID != "" {
		return append(lines, "Press Delete again to close this subagent")
	}
	if len(l.search.text) > 0 {
		return append(lines, "↑/↓ preview · Enter switch · Esc clear")
	}
	if l.index(l.selected) > 0 {
		return append(lines, "↑/↓ preview · Enter switch · Delete close · Esc back")
	}
	return append(lines, "↑/↓ preview · Enter switch · Esc back")
}

func withActivityNote(label string, note agent.ActivityNote, width int) string {
	if note.Text == "" {
		return label
	}
	if note.NeedsAttention {
		for _, hint := range []string{label, "Ctrl+X agents"} {
			line := note.Text + " · " + hint
			if uniseg.StringWidth(line) <= width {
				return line
			}
		}
		return clipPanelText(note.Text, max(0, width))
	}
	line := label + " · " + note.Text
	if uniseg.StringWidth(line) <= width {
		return line
	}
	return label
}

func subagentWaitLabel(note agent.ActivityNote, shortcut string) string {
	if note.WaitingOn == 0 {
		return ""
	}
	label := "• waiting on " + recapCount(note.WaitingOn, "subagent", "subagents")
	if note.WaitAge >= 0 {
		label += " (" + note.WaitAge.String() + ")"
	}
	return label + " · " + shortcut + " to view"
}

func agentSwitchKey(c *composer, hasImages bool) string {
	if len(c.text) == 0 && c.index == len(c.history) && !hasImages {
		return "↓"
	}
	return "Ctrl+X"
}

func agentDraftShortcut(shortcut string) string {
	if shortcut == "↓" {
		return "main ↓"
	}
	return "main · Ctrl+X"
}
