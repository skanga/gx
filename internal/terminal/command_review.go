package terminal

import (
	"encoding/json"
	"fmt"
	"strings"
	"unicode"

	"github.com/charmbracelet/x/term"

	"gx/internal/agent"
	"gx/internal/syntax"
)

type commandReview struct {
	title, command, reason, target, options string
	width, offset, page                     int
	inlineWidth, inlineRows                 int
	rows                                    []string
}

func newCommandReview(p agent.ApprovalPrompt) *commandReview {
	var args map[string]json.RawMessage
	if json.Unmarshal([]byte(p.Call.Arguments), &args) != nil {
		return nil
	}
	var command string
	if json.Unmarshal(args["command"], &command) != nil || command == "" {
		return nil
	}
	delete(args, "command")
	delete(args, "action")
	r := &commandReview{command: projectCommand(command), reason: statusLine(p.Explanation, 512), target: projectCommand(p.CommandTarget)}
	r.title = "Permission needed"
	if p.AgentName != "" {
		r.title = "Approval for " + statusLine(p.AgentName, 160)
	}
	if p.CommandRunner != "" {
		r.target += " (" + projectCommand(p.CommandRunner) + " runner)"
	}
	if len(args) > 0 {
		raw, _ := json.Marshal(args)
		r.options = string(raw)
	}
	return r
}

// LF separates shell lines. Show all other controls literally in the review.
func projectCommand(s string) string {
	var b strings.Builder
	for _, r := range s {
		if r != '\n' && (unicode.IsControl(r) || unicode.In(r, unicode.Cf)) {
			if r <= 255 {
				fmt.Fprintf(&b, "\\x%02x", r)
			} else {
				fmt.Fprintf(&b, "\\u%04x", r)
			}
		} else {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func (r *commandReview) layout(contentWidth int) {
	width := max(1, contentWidth)
	if r.width == width && r.rows != nil {
		return
	}
	r.width = width
	r.rows = nil
	for _, line := range strings.Split(r.command, "\n") {
		b := blockWriter{width: width}
		b.writeWords(line)
		r.rows = append(r.rows, strings.Split(b.out.String(), "\n")...)
	}
	if r.target != "" {
		r.rows = append(r.rows, wrapRows("Target: "+strings.ReplaceAll(r.target, "\n", "\\n"), width)...)
	}
	if r.options != "" {
		r.rows = append(r.rows, wrapRows("Arguments: "+projectCommand(r.options), width)...)
	}
}

func (r *commandReview) needsScreen(w, h int) bool {
	if w != r.inlineWidth || r.inlineRows == 0 {
		r.layout(w - 4)
		r.inlineWidth, r.inlineRows = w, len(r.rows)
	}
	// Three footer rows plus six compact or nine spacious permission rows.
	overhead := 9
	if h >= 34 {
		overhead = 12
	}
	return w <= 4 || r.inlineRows+overhead > h
}

const commandQuestion = "Would you like to run the following command?"

func (m *approvalMenu) hasReview() bool {
	return m != nil && (m.review != nil || m.command != nil || m.mcp != nil)
}

func (m *approvalMenu) inlineCommandRows(w, h int, typed, title string, palette syntax.Palette) []string {
	r := m.command
	r.layout(w - 4)
	rows := []string{clipPanelText(title+" · Choose one", w), clipPanelText(commandQuestion, w), clipPanelText(r.reason, w)}
	for i, line := range r.rows {
		prefix := "    "
		if i == 0 {
			prefix = "  $ "
		}
		rows = append(rows, clipPanelText(prefix+line, w))
	}
	return append(rows, m.rows(w, h-len(rows), typed, palette)...)
}

func (m *approvalMenu) fullScreen(fd uintptr) bool {
	if m == nil {
		return false
	}
	if m.review != nil || m.mcp != nil {
		return true
	}
	if m.command == nil {
		return false
	}
	w, h, err := term.GetSize(fd)
	return err == nil && m.command.needsScreen(w, h)
}

func (m *approvalMenu) scroll(k key) bool {
	if m.review != nil {
		return m.review.scroll(k)
	}
	r := m.command
	if r == nil {
		return false
	}
	switch k {
	case wheelDown:
		r.offset += 3
	case wheelUp:
		r.offset -= 3
	case pageDown:
		r.offset += max(1, r.page)
	case pageUp:
		r.offset -= max(1, r.page)
	default:
		return false
	}
	return true
}

func (t *Terminal) paintCommandReview(m *approvalMenu, w, h int, typed, title string, palette syntax.Palette) {
	r := m.command
	r.layout(w - 5)
	controls := m.rows(w, min(h, len(m.choices)), typed, palette)
	var rows []string
	if h >= 13 {
		divider := strings.Repeat("─", w)
		rows = []string{divider, clipPanelText(title+" · Choose one", w), clipPanelText(commandQuestion, w), clipPanelText(r.reason, w), ""}
		controls = append(controls, "", divider)
		hint := commandDecisionHint(w, len(m.choices), true, m.feedbackHint())
		controls = append(controls, hint)
	}
	r.page = max(0, h-len(rows)-len(controls))
	r.offset = min(max(0, r.offset), max(0, len(r.rows)-r.page))
	for i := 0; i < r.page; i++ {
		row := ""
		if n := r.offset + i; n < len(r.rows) {
			prefix := "    "
			if n == 0 {
				prefix = "  $ "
			}
			row = clipPanelText(prefix+r.rows[n], w)
		}
		rows = append(rows, row)
	}
	rows = append(rows, controls...)
	_ = t.writeControl("\x1b[?2026h\x1b[H\x1b[2J" + strings.Join(rows, "\r\n") + "\x1b[?2026l")
}

func commandDecisionHint(width, choices int, scroll bool, amendHint string) string {
	keys := fmt.Sprintf("1–%d choose · ", choices)
	const confirm = "Enter confirm · Esc cancel"
	wheel := ""
	if scroll {
		wheel = "wheel scroll · "
	}
	for _, hint := range []string{keys + "↑↓ options · " + amendHint + wheel + confirm, keys + wheel + confirm, confirm} {
		if blockWidth(hint) <= width {
			return hint
		}
	}
	return clipPanelText("Esc cancel", width)
}
