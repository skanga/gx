package terminal

import (
	"fmt"
	"runtime/debug"
	"strconv"
	"strings"
	"unicode"

	"github.com/charmbracelet/x/term"
	"github.com/rivo/uniseg"

	"gx/internal/provider"
)

type statusField struct{ label, value string }

func (t *Terminal) statusFields() []statusField {
	s := t.Agent.Session
	sessionLabel := "none · this shell can't save sessions"
	if id := s.ID(); id != "" {
		state := "not saved yet"
		if s.SavedID() != "" {
			state = "saved"
		}
		sessionLabel = id + " · " + state
	}
	fields := []statusField{{"Session", sessionLabel}, {"Model", t.Model}}
	auth := "none"
	if c, ok := t.Agent.Provider.(*provider.Client); ok {
		fields = append(fields, statusField{"Provider", c.Protocol})
		if origin := c.EndpointOrigin(); origin != "" {
			fields = append(fields, statusField{"Endpoint", origin})
		}
		auth = c.LocalAuth().String()
	}
	limit := "unlimited"
	if n := t.Agent.Workspace.MaxAgentSteps; n > 0 {
		limit = strconv.FormatUint(n, 10)
	}
	return append(fields, statusField{"Auth", auth}, statusField{"Permissions", t.Agent.Mode},
		statusField{"Workspace", t.Repo}, statusField{"Turns", strconv.Itoa(s.TurnCount())},
		statusField{"Session grants", strconv.Itoa(len(t.Agent.SessionGrants()))}, statusField{"Step limit", limit}, statusField{"Build", terminalBuild()})
}

func terminalBuild() string {
	if info, ok := debug.ReadBuildInfo(); ok && info.Main.Version != "" {
		return info.Main.Version
	}
	return "(devel)"
}

func statusRows(fields []statusField, width int) []string {
	var rows []string
	for _, field := range fields {
		label := field.label + "  "
		value := strings.Map(func(r rune) rune {
			if unicode.IsControl(r) {
				return '�'
			}
			return r
		}, field.value)
		// Keep identifiers and path components together when they fit on
		// the next line. Split oversized components at grapheme boundaries.
		line := strings.TrimSpace(label)
		padding := "  "
		wordStart := 0
		writeWord := func(word string) {
			if uniseg.StringWidth(line+padding+word) > width && line != "" {
				rows = append(rows, strings.TrimRight(line, " "))
				line = ""
				padding = "  "
			}
			line += padding
			padding = ""
			g := uniseg.NewGraphemes(word)
			cells := uniseg.StringWidth(line)
			for g.Next() {
				if cells+g.Width() > width && cells > 0 {
					rows = append(rows, line)
					line, cells = "", 0
				}
				line += g.Str()
				cells += g.Width()
			}
		}
		for i, r := range value {
			if r == ' ' || r == '/' || r == '\\' {
				writeWord(value[wordStart : i+1])
				wordStart = i + 1
			}
		}
		if wordStart < len(value) {
			writeWord(value[wordStart:])
		}
		rows = append(rows, strings.TrimRight(line, " "))
	}
	return rows
}

// Keep the cursor at the first panel row so streaming output can erase
// the panel, write complete transcript lines, then repaint it below them.
func (t *Terminal) drawStatus(offset int) int {
	width, height, err := term.GetSize(t.fd)
	if err != nil || width < 2 || height < 4 {
		width, height = 80, 24
	}
	rows := statusRows(t.statusFields(), width)
	count := min(len(rows), max(1, height-5))
	offset = max(0, min(offset, len(rows)-count))
	lines := append([]string{"Status"}, rows[offset:offset+count]...)
	hint := "esc close"
	if count < len(rows) {
		hint = "↑↓ scroll     esc close"
	}
	if uniseg.StringWidth(hint) <= width {
		lines = append(lines, hint)
	}
	t.drawPanel(lines)
	return offset
}

func (t *Terminal) drawPanel(lines []string) { t.drawPanelAt(lines, 0, 0) }

func (t *Terminal) drawPanelAt(lines []string, row, column int) {
	frame := strings.Join(lines, "\r\n") + "\r"
	if up := len(lines) - 1 - row; up > 0 {
		frame += fmt.Sprintf("\x1b[%dA", up)
	}
	if column > 0 {
		frame += fmt.Sprintf("\x1b[%dC", column)
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.lineOpen {
		t.display.append("\n", nil)
		fmt.Fprint(t.Out, "\r\n")
		t.lineOpen = false
	}
	t.eraseFrame()
	t.frameAbove = row
	t.frame = frame
	fmt.Fprint(t.Out, frame)
}
