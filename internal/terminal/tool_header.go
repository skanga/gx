package terminal

import "strings"

// Keep phrases separate so a comma in a filename or command is never
// mistaken for a boundary. command is the zero-based phrase with the mark.
type toolHeader struct {
	lead                 string
	parts                []string
	command              int
	mark, states, hidden string
}

func (h toolHeader) line(width int) string {
	if h.lead == "" {
		return ""
	}
	for kept := len(h.parts); kept >= 0; kept-- {
		body := h.lead
		for _, part := range h.parts[:kept] {
			body += ", " + part
		}
		if kept < len(h.parts) {
			body += " …"
		}
		tail := h.mark + h.states
		if h.command > kept {
			tail = h.hidden
		}
		if width <= 0 || blockWidth(body+tail) <= width {
			return body + tail + "\n"
		}
		if kept == 0 {
			body = h.lead
			if blockWidth(body+tail) <= width {
				return body + tail + "\n"
			}
			if blockWidth(tail)*2 > width {
				body += tail
				tail = ""
			}
			return clipPanelText(body, width-blockWidth(tail)-1) + "…" + tail + "\n"
		}
	}
	return ""
}

// Retain the original text for reflow when a terminal widens. Header
// clipping runs last because the other layouts use offsets in that text.
func (g toolGroup) layout(collapsed bool) (string, func(int) string) {
	if len(g.pendingWeb) > 0 {
		g = g.withPendingSearches()
	}
	shown := g.text(collapsed)
	var rows func(int) string
	if !collapsed {
		rows = g.explorationLayout(shown)
		if len(g.webRows) > 0 || g.counts["web_fetch"] != nil {
			rows = g.webLayout(shown, rows)
		}
	}
	if (len(g.diagnostics) > 0 || len(g.batches) > 0) && !g.summaryOnly(collapsed) {
		rows = g.commandLayout(shown, rows)
	}
	if len(g.order) == 0 || len(g.rows) < 2 && !g.summaryOnly(collapsed) {
		return shown, rows
	}
	header := g.summary(collapsed)
	return shown, func(width int) string {
		text := shown
		if rows != nil {
			text = rows(width)
		}
		_, rest, _ := strings.Cut(text, "\n")
		return header.line(width) + rest
	}
}
