package terminal

import (
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/rivo/uniseg"

	"gx/internal/mcp"
	"gx/internal/model"
	"gx/internal/provider"
	"gx/internal/syntax"
	"gx/internal/workspace"
)

type key int32

const (
	left key = 0x110000 + iota
	right
	up
	down
	home
	end
	del
	wordLeft
	wordRight
	deleteWordLeft
	deleteWordRight
	redoEdit
	pageUp
	pageDown
	selectPageUp
	selectPageDown
	wheelUp
	wheelDown
	backTab
	selectLeft
	selectRight
	selectUp
	selectDown
	selectWordLeft
	selectWordRight
	selectHome
	selectEnd
	selectAll
	draftStart
	draftEnd
	selectDraftStart
	selectDraftEnd
	paragraphUp
	paragraphDown
	selectParagraphUp
	selectParagraphDown
	insertNewline
	continueLine
	backProviderColumn
	copySelection
	cutSelection
	openAllSessions
)

type boundSkill struct {
	start     int
	skill     workspace.Skill
	ownsSpace bool
}

func (b boundSkill) end() int { return b.start + 1 + utf8.RuneCountInString(b.skill.Name) }

type killedText struct {
	blocks []pasteBlock
	text   []rune
	bound  []boundSkill
}

type composer struct {
	childImages       []model.Image
	keyProvider       string
	approval          *approvalMenu
	mods              bool
	pastes            []pasteBlock
	lastPasteID       int
	lastImageID       int
	limitRejected     bool
	edits             editHistory
	killed            killedText
	slash             slashMenu
	loadSkills        func() []workspace.Skill
	launchOptions     func() []slashCommand
	themeOptions      func() []slashCommand
	effortOptions     func() ([]string, string)
	modelOptions      func() ([]provider.CatalogModel, string, string)
	providerOptions   func() ([]string, string)
	providerSources   map[string]string
	googleMethods     bool
	gatewayMethods    bool
	gatewayKeys       []string
	gatewayActiveKey  string
	copyReplies       func() (string, []string)
	loadServers       func() []mcp.ServerCompletion
	bound             []boundSkill
	inline            *inlineSkills
	files             *filePicker
	workspaceActions  []string
	workspaceAction   int
	text              []rune
	anchor            int
	selecting         bool
	cursor            int
	preferredColumn   int
	movingVertically  bool
	visibleFirst      int
	visibleLast       int
	firstPrefixCells  int
	rows              []draftRow
	pageRows          int
	layoutCols        int
	layoutFirstWidth  int
	autoSpaceCursor   int
	historyImageBytes int
	history           []draftSnapshot
	index             int
	draft             draftSnapshot
}

// A draft can be stashed while the composer displays a history entry.
func (c *composer) hasUnsentDraft() bool {
	return len(c.childImages) != 0 || len(c.text) != 0 || c.index < len(c.history) && c.draft.visible != ""
}

func (c *composer) set(text string) {
	c.setDraft(strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, text))
}

func (c *composer) setDraft(text string) {
	c.selecting = false
	c.edits = editHistory{}
	c.movingVertically = false
	c.rows = nil
	c.slash = slashMenu{}
	c.autoSpaceCursor = 0
	c.pastes = nil
	c.lastPasteID = 0
	c.bound = nil
	c.inline = nil
	c.files = nil
	c.workspaceActions = nil
	c.workspaceAction = 0
	c.text = []rune(strings.Map(func(r rune) rune {
		if r != '\n' && r != '\t' && unicode.IsControl(r) {
			return ' '
		}
		return r
	}, text))
	c.cursor = len(c.text)
}

func (c *composer) clear() {
	c.set("")
	c.index = len(c.history)
	c.draft = draftSnapshot{}
}

func (c *composer) remember(line string) (dropped int) {
	d := draftSnapshot{visible: line}
	if (len(c.pastes) > 0 || len(c.bound) > 0) && c.expandedDraft() == line {
		d = c.snapshot()
	}
	if line != "" && (len(c.history) == 0 || d.visible != c.history[len(c.history)-1].visible || !slices.Equal(d.blocks, c.history[len(c.history)-1].blocks) || !slices.EqualFunc(d.bound, c.history[len(c.history)-1].bound, sameSkillBinding)) {
		c.history = append(c.history, d)
		c.historyImageBytes += d.imageBytes()
		for len(c.history) > 100 || c.historyImageBytes > 64<<20 && len(c.history) > 1 {
			c.historyImageBytes -= c.history[0].imageBytes()
			c.history[0] = draftSnapshot{}
			c.history = c.history[1:]
			dropped++
		}
	}
	c.clear()
	return dropped
}

// Share immutable recall entries across agent screens. Each screen retains
// its own unsent draft and position, including while browsing older entries.
func (c *composer) followHistory(source *composer, dropped int) {
	if c.index == len(c.history) {
		c.index = len(source.history)
	} else {
		c.index = max(0, c.index-dropped)
	}
	c.history, c.historyImageBytes = source.history, source.historyImageBytes
}

func (c *composer) selectedRange() (int, int) {
	if c.selecting {
		return min(c.anchor, c.cursor), max(c.anchor, c.cursor)
	}
	return c.cursor, c.cursor
}

func (c *composer) insertAtSelection(chars []rune, blocks []pasteBlock) bool {
	start, end := c.selectedRange()
	return c.replaceWithPastes(start, end, chars, start+len(chars), blocks)
}

var selectionMotion = map[key]key{
	selectLeft: left, selectRight: right, selectUp: up, selectDown: down,
	selectDraftStart: draftStart, selectDraftEnd: draftEnd,
	selectPageUp: pageUp, selectPageDown: pageDown,
	selectParagraphUp: paragraphUp, selectParagraphDown: paragraphDown,
	selectWordLeft: wordLeft, selectWordRight: wordRight, selectHome: home, selectEnd: end,
}

// Only the draft that owns Enter can turn it into a line continuation.
func (c *composer) draftKey(k key) key {
	if k == insertNewline {
		return 10
	}
	if k == 13 && c.cursor > 0 && c.text[c.cursor-1] == '\\' {
		return continueLine
	}
	return k
}

func (c *composer) edit(k key) {
	if k == copySelection || k == cutSelection {
		start, end := c.selectedRange()
		if start == end || !writeClipboard(string(c.text[start:end])) {
			return
		}
		if k == cutSelection {
			c.autoSpaceCursor = 0
			c.replaceText(start, end, nil, start)
		}
		return
	}
	motion, extend := selectionMotion[k]
	if extend {
		if !c.selecting {
			c.anchor = c.cursor
		}
		c.selecting = true
		k = motion
	}
	start, stop := c.selectedRange()
	if k != up && k != down && k != pageUp && k != pageDown && k != 14 && k != 16 {
		c.movingVertically = false
	}
	if c.autoSpaceCursor != 0 {
		claim := k == ' ' && c.cursor == c.autoSpaceCursor && c.text[c.cursor-1] == ' '
		c.autoSpaceCursor = 0
		if claim {
			for i := range c.bound {
				if c.bound[i].end() == c.cursor-1 {
					c.bound[i].ownsSpace = false
				}
			}
			return
		}
	}
	yankStart := start
	var yank killedText
	switch k {
	case continueLine:
		c.replaceText(c.cursor-1, c.cursor, []rune{'\n'}, c.cursor)
	case 10:
		c.insertAtSelection([]rune{'\n'}, nil)
	case selectAll:
		c.anchor, c.cursor = 0, len(c.text)
		c.selecting = c.cursor > 0
	case 31, redoEdit:
		c.replayEdit(k == redoEdit)
	case wordLeft, wordRight:
		if !extend && start != stop {
			if k == wordLeft {
				c.cursor = start
			} else {
				c.cursor = stop
			}
		} else {
			c.cursor = c.wordBoundary(k)
		}
	case deleteWordLeft, deleteWordRight, 8, 127, del, 4:
		if start == stop {
			start, stop = c.editRange(k)
		}
		c.replaceText(start, stop, nil, start)
	case left, 2:
		if !extend && start != stop {
			c.cursor = start
		} else {
			c.cursor, _ = c.editRange(left)
		}
	case right, 6:
		if !extend && start != stop {
			c.cursor = stop
		} else {
			_, c.cursor = c.editRange(right)
		}
	case draftStart:
		c.cursor = 0
	case draftEnd:
		c.cursor = len(c.text)
	case paragraphUp, paragraphDown:
		c.cursor = c.paragraphBoundary(k)
	case home, 1:
		c.cursor = c.lineStart(c.cursor)
	case end, 5:
		c.cursor = c.lineEnd(c.cursor)
	case 21, 11, 23:
		start, end := c.cursor, c.cursor
		switch {
		case c.selecting:
			start, end = c.selectedRange()
		case k == 21:
			start = c.lineStart(c.cursor)
			if start == c.cursor && start > 0 {
				start--
			}
		case k == 11:
			end = c.lineEnd(c.cursor)
			if end == c.cursor && end < len(c.text) {
				end++
			}
		case k == 23:
			start = c.whitespaceWordStart()
		}
		if start < end {
			c.captureKill(start, end)
			c.replaceText(start, end, nil, start)
		}
	case 25:
		if len(c.killed.text) == 0 {
			return
		}
		yank = c.freshImageIDs(c.killed)
		if !c.insertAtSelection(yank.text, yank.blocks) {
			return
		}
	case pageUp, pageDown:
		if !c.moveVisualRow(verticalDelta(k, c.pageRows)) {
			c.movingVertically = false
			c.selecting = start != stop
			return
		}
	case up, 16:
		if c.moveVisualRow(-1) {
			break
		}
		if start := c.lineStart(c.cursor); start > 0 {
			c.moveToLine(draftRow{start: start}, draftRow{start: c.lineStart(start - 1), last: start - 1})
			break
		}
		c.movingVertically = false
		if !extend && c.cursor > 0 {
			c.cursor = 0
			break
		}
		if !extend && c.index > 0 {
			if c.index == len(c.history) {
				c.draft = c.snapshot()
			}
			c.index--
			c.recall(c.history[c.index])
		}
	case down, 14:
		if c.moveVisualRow(1) {
			break
		}
		if end := c.lineEnd(c.cursor); end < len(c.text) {
			c.moveToLine(draftRow{start: c.lineStart(c.cursor)}, draftRow{start: end + 1, last: c.lineEnd(end + 1)})
			break
		}
		c.movingVertically = false
		if !extend && c.cursor < len(c.text) {
			c.cursor = len(c.text)
			break
		}
		if !extend && c.index < len(c.history) {
			c.index++
			if c.index == len(c.history) {
				c.restoreDraft(c.draft)
			} else {
				c.recall(c.history[c.index])
			}
		}
	default:
		r := rune(k)
		if k == '\t' {
			r = ' '
		}
		if k >= 0 && k <= unicode.MaxRune && !unicode.IsControl(r) {
			c.insertAtSelection([]rune{r}, nil)
		}
	}
	switch k {
	case left, right, 2, 6, wordLeft, wordRight, home, end, draftStart, draftEnd, paragraphUp, paragraphDown, 1, 5, up, down, pageUp, pageDown, 14, 16:
		c.selecting = extend && c.anchor != c.cursor
	}
	if k == 25 && len(yank.bound) != 0 {
		c.edits = editHistory{}
		at := len(c.bound)
		for i, b := range c.bound {
			if b.start >= yankStart {
				at = i
				break
			}
		}
		c.bound = slices.Insert(c.bound, at, yank.bound...)
		for i := range yank.bound {
			c.bound[at+i].start += yankStart
		}
	}
}

// Renumber restored images while keeping the cut buffer reusable.
func (c *composer) freshImageIDs(k killedText) killedText {
	if !slices.ContainsFunc(k.blocks, func(b pasteBlock) bool { return b.image != nil }) {
		return k
	}
	result := killedText{bound: slices.Clone(k.bound)}
	at, next := 0, c.lastImageID
	for _, b := range k.blocks {
		result.text = append(result.text, k.text[at:b.start]...)
		label := k.text[b.start:b.end]
		at = b.end
		if b.image != nil {
			next++
			label, b = imageBlock(next, b.image)
		}
		b.start = len(result.text)
		result.text = append(result.text, label...)
		b.end = len(result.text)
		result.blocks = append(result.blocks, b)
	}
	result.text = append(result.text, k.text[at:]...)
	for i, skill := range k.bound {
		for j, b := range k.blocks {
			if b.end <= skill.start {
				result.bound[i].start = skill.start + result.blocks[j].end - b.end
			}
		}
	}
	return result
}

func (c *composer) captureKill(start, end int) {
	kill := killedText{blocks: c.blocksIn(start, end), text: slices.Clone(c.text[start:end])}
	for _, b := range c.bound {
		if b.start >= start && b.end() <= end {
			b.ownsSpace = b.ownsSpace && b.end() < end && c.text[b.end()] == ' '
			b.start -= start
			kill.bound = append(kill.bound, b)
		}
	}
	c.killed = kill
}

func (c *composer) whitespaceWordStart() int {
	start := c.cursor
	line := c.lineStart(start)
	for start > line && (c.text[start-1] == ' ' || c.text[start-1] == '\t') {
		start--
	}
	wordEnd := start
	for start > line && c.text[start-1] != ' ' && c.text[start-1] != '\t' {
		start--
	}
	// A bound skill may contain spaces, or touch ordinary text on its left.
	// The first skill encountered while moving left ends the cut.
	for i := len(c.bound) - 1; i >= 0; i-- {
		b := c.bound[i]
		if end := b.end(); end >= start && end <= wordEnd {
			return b.start
		}
	}
	for _, b := range c.pastes {
		if b.start < start && start < b.end {
			return b.start
		}
	}
	return start
}

func wordCharacter(r rune) bool {
	return r >= 0xc0 || r == '_' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9'
}

// editRange returns the character, word, or bound skill touched by this key.
func (c *composer) editRange(k key) (int, int) {
	backward := k == left || k == deleteWordLeft || k == 8 || k == 127
	stop := len(c.text)
	for _, b := range c.pastes {
		if backward && b.start < c.cursor && c.cursor <= b.end || !backward && b.start <= c.cursor && c.cursor < b.end {
			return b.start, b.end
		}
		if b.start > c.cursor {
			stop = min(stop, b.start)
		}
	}
	for _, b := range c.bound {
		end := b.end()
		if backward && b.start < c.cursor && c.cursor <= end {
			return b.start, end
		}
		if !backward && b.start <= c.cursor && c.cursor < end {
			if k != right && c.cursor == b.start && b.ownsSpace && end < len(c.text) && c.text[end] == ' ' {
				end++
			}
			return b.start, end
		}
		if b.start > c.cursor {
			stop = min(stop, b.start)
		}
	}
	if k == left || k == 8 || k == 127 {
		if c.cursor > 1 && c.text[c.cursor-1] < utf8.RuneSelf && c.text[c.cursor-2] < utf8.RuneSelf {
			return c.cursor - 1, c.cursor
		}
		start, end := 0, 0
		clusters := uniseg.NewGraphemes(string(c.text[:c.cursor]))
		for clusters.Next() {
			start = end
			end += utf8.RuneCountInString(clusters.Str())
		}
		return start, c.cursor
	}
	if k == right || k == del || k == 4 {
		if c.cursor+1 < stop && c.text[c.cursor] < utf8.RuneSelf && c.text[c.cursor+1] < utf8.RuneSelf {
			return c.cursor, c.cursor + 1
		}
		clusters := uniseg.NewGraphemes(string(c.text[c.cursor:stop]))
		if clusters.Next() {
			return c.cursor, c.cursor + utf8.RuneCountInString(clusters.Str())
		}
		return c.cursor, c.cursor
	}
	if k == deleteWordLeft {
		return c.wordBoundary(wordLeft), c.cursor
	}
	end := c.cursor
	for end < stop && wordCharacter(c.text[end]) {
		end++
	}
	for end < stop && !wordCharacter(c.text[end]) {
		end++
	}
	return c.cursor, end
}

// Word motion uses fx's character classes and treats a bound skill as one
// editable token. Cursor and binding offsets are measured in runes.
func (c *composer) wordBoundary(direction key) int {
	start, stop := 0, c.cursor
	fallback := 0
	if direction == wordRight {
		start, stop, fallback = c.cursor, len(c.text), len(c.text)
	}
	for _, binding := range c.bound {
		end := binding.end()
		if direction == wordLeft && end <= c.cursor && end > start {
			start, fallback = end, binding.start
		}
		if direction == wordRight && binding.start >= c.cursor && binding.start < stop {
			stop, fallback = binding.start, end
		}
	}
	for _, b := range c.pastes {
		if direction == wordLeft && b.end <= c.cursor && b.end >= start {
			if b.end == c.cursor {
				return b.start
			}
			start, fallback = b.end, b.end
		}
		if direction == wordRight && b.start >= c.cursor && b.start <= stop {
			if b.start == c.cursor {
				return b.end
			}
			stop, fallback = b.start, b.start
		}
	}
	inWord := false
	offset := start
	clusters := uniseg.NewGraphemes(string(c.text[start:stop]))
	for clusters.Next() {
		r := c.text[offset]
		word := wordCharacter(r)
		if direction == wordRight && inWord && !word {
			return offset
		}
		if direction == wordLeft && word && !inWord && offset != start {
			fallback = offset
		}
		offset += utf8.RuneCountInString(clusters.Str())
		inWord = word
	}
	if direction == wordRight && inWord {
		return stop
	}
	return fallback
}

func (c *composer) lineStart(at int) int {
	for at > 0 && c.text[at-1] != '\n' {
		at--
	}
	return at
}

func (c *composer) lineEnd(at int) int {
	for at < len(c.text) && c.text[at] != '\n' {
		at++
	}
	return at
}

// Paragraphs are runs of nonblank logical lines. Wrapping does not create a paragraph.
func (c *composer) paragraphBoundary(direction key) int {
	start := c.lineStart(c.cursor)
	if direction == paragraphUp && start == c.cursor && start > 0 {
		start = c.lineStart(start - 1)
	}
	crossedBoundary := false
	for {
		end := c.lineEnd(start)
		blank := true
		for _, r := range c.text[start:end] {
			if r != ' ' && r != '\t' && r != '\r' {
				blank = false
				break
			}
		}
		if direction == paragraphUp {
			if blank && crossedBoundary {
				return end + 1
			}
			crossedBoundary = !blank
			if start == 0 {
				return 0
			}
			start = c.lineStart(start - 1)
		} else {
			if !blank && crossedBoundary {
				return start
			}
			crossedBoundary = blank
			if end == len(c.text) {
				return end
			}
			start = end + 1
		}
	}
}

// Move vertically by display cells, keeping the cursor at a grapheme boundary.
func (c *composer) moveToLine(source, target draftRow) {
	if !c.movingVertically {
		c.preferredColumn = blockWidth(c.rowSegment(source, c.cursor, syntax.Palette{}))
		c.movingVertically = true
	}
	c.cursor = c.offsetAtColumn(target, c.preferredColumn)
}

func (c *composer) offsetAtColumn(target draftRow, preferred int) int {
	column := preferred
	clusters := uniseg.NewGraphemes(string(c.text[target.start:target.last]))
	offset := target.start
	for clusters.Next() {
		width := clusters.Width()
		if clusters.Str() == "\t" {
			width = draftTabWidth(target.prefix, preferred-column, target.width)
		}
		if c.hiddenSkillPrefix(offset) {
			width = 0
		}
		if width > column {
			break
		}
		column -= width
		offset += utf8.RuneCountInString(clusters.Str())
	}
	for _, b := range c.bound {
		if offset > b.start && offset < b.end() {
			offset = b.start
			break
		}
	}
	for _, b := range c.pastes {
		if offset > b.start && offset < b.end {
			offset = b.start
			break
		}
	}
	return offset
}

func displayText(text []rune) string {
	return strings.ReplaceAll(clean(string(text)), "\t", "    ")
}

// Tabs occupy four display cells in the composer. Keep their original bytes
// in the draft, including when it is recalled and edited.
func displayCell(r rune) string {
	if r == '\t' {
		return "    "
	}
	return string(r)
}

// Keep the cursor visible without wrapping into scrollback. Measure visible
// text in terminal cells, including wide characters and combining marks.
func (c *composer) viewport(width int) (text string, back int) {
	return c.draftViewport(c.cursor, width, syntax.Palette{})
}

func (c *composer) hiddenSkillPrefix(i int) bool {
	if c.text[i] != '$' {
		return false
	}
	for _, b := range c.bound {
		if b.start == i {
			return true
		}
	}
	return false
}

// Render the visible slice of each selected name. The dollar sign remains in
// the editable buffer and the prompt passed to the provider.
func (c *composer) draftLiteral(start, stop int) string {
	var out strings.Builder
	for _, block := range c.pastes {
		if block.image == nil || block.start < start || block.end > stop {
			continue
		}
		out.WriteString(displayText(c.text[start:block.start]))
		label := imageLabel{label: displayText(c.text[block.start:block.end]), path: imagePathForLink(*block.image)}
		out.WriteString(label.render())
		start = block.end
	}
	if out.Len() == 0 {
		return displayText(c.text[start:stop])
	}
	out.WriteString(displayText(c.text[start:stop]))
	return out.String()
}

func (c *composer) renderDraftRange(start, stop int, palette syntax.Palette) string {
	if len(c.bound) == 0 {
		return c.draftLiteral(start, stop)
	}
	var out strings.Builder
	at := start
	for _, b := range c.bound {
		if b.end() <= start {
			continue
		}
		if b.start >= stop {
			break
		}
		if at < b.start {
			out.WriteString(c.draftLiteral(at, b.start))
		}
		lo, hi := max(at, b.start+1), min(stop, b.end())
		if lo < hi {
			out.WriteString(palette.Paint("tag", displayText(c.text[lo:hi])))
		}
		at = hi
	}
	out.WriteString(c.draftLiteral(at, stop))
	return out.String()
}

func (c *composer) draftViewport(cursor, width int, palette syntax.Palette) (text string, back int) {
	start, stop := c.viewportBounds(cursor, width)
	return c.renderDraftRange(start, stop, palette), blockWidth(c.renderDraftRange(cursor, stop, syntax.Palette{}))
}

func (c *composer) viewportBounds(cursor, width int) (int, int) {
	// An ASCII-only viewport needs no scan of the rest of the draft. Index
	// grapheme clusters on demand when a Unicode character reaches the window.
	type cell struct{ start, end, width int }
	var clusters map[int]cell
	cellAt := func(i int) cell {
		if c.hiddenSkillPrefix(i) {
			return cell{i, i + 1, 0}
		}
		if clusters == nil && (c.text[i] >= utf8.RuneSelf || i+1 < len(c.text) && c.text[i+1] >= utf8.RuneSelf) {
			clusters = make(map[int]cell)
			start := c.lineStart(i)
			g := uniseg.NewGraphemes(string(c.text[start:c.lineEnd(i)]))
			for g.Next() {
				n := utf8.RuneCountInString(g.Str())
				if n > 1 {
					for j := start; j < start+n; j++ {
						clusters[j] = cell{start, start + n, g.Width()}
					}
				}
				start += n
			}
		}
		if cluster, ok := clusters[i]; ok {
			return cluster
		}
		return cell{i, i + 1, uniseg.StringWidth(displayCell(c.text[i]))}
	}
	start, stop := cursor, cursor
	cells := 0
	leftWidth := width
	if stop < len(c.text) && c.text[stop] != '\n' {
		leftWidth = max(0, width-cellAt(stop).width)
	}
	for start > 0 && c.text[start-1] != '\n' {
		cell := cellAt(start - 1)
		if cells+cell.width > leftWidth {
			break
		}
		cells += cell.width
		start = cell.start
	}
	for stop < len(c.text) && c.text[stop] != '\n' {
		cell := cellAt(stop)
		if cells+cell.width > width {
			break
		}
		cells += cell.width
		stop = cell.end
	}
	return start, stop
}

func clean(s string) string {
	return strings.Map(func(r rune) rune {
		if r != '\n' && r != '\t' && unicode.IsControl(r) {
			return '�'
		}
		return r
	}, s)
}

// editFilter reports whether a menu needs to rebuild its results. Cursor
// movement and ignored shortcuts must preserve the highlighted row.
func (c *composer) editFilter(ev inputEvent) bool {
	before := string(c.text)
	if ev.pasted {
		text := strings.Join(strings.Fields(ev.line), " ")
		if text == "" {
			return false
		}
		c.insertPaste(text, false)
	} else {
		c.edit(ev.key)
	}
	return before != string(c.text)
}
