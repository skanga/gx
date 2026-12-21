package terminal

import (
	"cmp"
	"fmt"
	"runtime/debug"
	"strconv"
	"strings"
	"unicode"

	"github.com/rivo/uniseg"

	"gx/internal/gateway"
	"gx/internal/profile"
	"gx/internal/provider"
	"gx/internal/syntax"
)

type statusField struct{ label, value string }

// Read provider and profile state once per panel. Only live session facts
// are recomputed when streaming output or a completed approval redraws it.
func (t *Terminal) openStatusPanel() func() []statusField {
	fields := t.statusProviderFields()
	channel := cmp.Or(t.Build.Channel, "stable")
	updates, err := profile.SavedUpdateChannel(t.Storage)
	if err != nil {
		updates = "unavailable"
	}
	build := channel
	if r := t.Build.Revision; r != "" {
		build += " · " + r[:min(len(r), 12)]
	}
	saved := t.Agent.Session.WhenSaved()
	return func() []statusField {
		s := t.Agent.Session
		sessionLabel := "none · this shell can't save sessions"
		if id := s.ID(); id != "" {
			state := "not saved yet"
			select {
			case <-saved:
				state = "saved"
			default:
			}
			sessionLabel = id + " · " + state
		}
		rows := append([]statusField{{"Session", sessionLabel}, {"Model", t.Model}}, fields...)
		limit := "unlimited"
		if n := t.Agent.Workspace.MaxAgentSteps; n > 0 {
			limit = strconv.FormatUint(n, 10)
		}
		requested := "not requested"
		if t.ultrafastMode() {
			requested = "requested"
		}
		mode := t.Agent.PermissionMode()
		if mode == "full-access" {
			mode = "full access"
		}
		return append(rows,
			statusField{"Permissions", mode},
			statusField{"Workspace", t.launchDirectory()},
			statusField{"Turns", strconv.Itoa(s.TurnCount())},
			statusField{"Session grants", strconv.Itoa(sessionGrantCount(t.Agent.SessionGrants()))},
			statusField{"Step limit", limit},
			statusField{"Ultrafast", requested},
			statusField{"Updates", cmp.Or(updates, channel)},
			statusField{"Build", build},
		)
	}
}

func (t *Terminal) statusProviderFields() []statusField {
	var fields []statusField
	auth := provider.AuthStatus{Source: "none"}
	if c, ok := t.Agent.Provider.(*provider.Client); ok {
		status := c.Status(t.NewProvider)
		if status.Name != "" {
			fields = append(fields, statusField{"Provider", status.Name})
		}
		if status.Endpoint != "" {
			fields = append(fields, statusField{"Endpoint", status.Endpoint})
		}
		if status.Name != "" {
			fields = append(fields, statusField{"Connected", status.ConnectedLabel})
		}
		auth = status.Auth
		if c.Protocol == "gateway" && c.Connection == nil && auth.Source == "unavailable" && t.Storage != "" {
			if _, err := profile.SavedCredentialSource(t.Storage); err != nil {
				return []statusField{{"Settings", "couldn't be read: " + gateway.SafeLine(err.Error())}}
			}
		}
	}
	help := auth.Help
	auth.Help = ""
	fields = append(fields, statusField{"Auth", auth.String()})
	if help != "" {
		fields = append(fields, statusField{"Auth help", help})
	}
	if auth.Team != "" {
		fields = append(fields, statusField{"Team", auth.Team})
	}
	return fields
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

// statusBreak prefers a word boundary, then a path separator, then the
// last complete grapheme. Consume the whole space run at a soft break.
func statusBreak(text string, width int) (string, string) {
	g := uniseg.NewGraphemes(text)
	space, slash, end := -1, 0, 0
	for g.Next() {
		start, next := g.Positions()
		width -= g.Width()
		if width < 0 {
			switch {
			case start == 0:
				end = next
			case space > 0:
				end = space
				if trimmed := strings.TrimRight(text[:space], " "); trimmed != "" {
					end = len(trimmed)
				}
			case slash > 0:
				end = slash
			}
			return text[:end], strings.TrimLeft(text[end:], " ")
		}
		switch g.Str() {
		case " ":
			space = start
		case "/", "\\":
			slash = next
		}
		end = next
	}
	return text, ""
}

func statusPanelRows(fields []statusField, width int, palette syntax.Palette) []string {
	longest := 0
	for _, field := range fields {
		longest = max(longest, uniseg.StringWidth(field.label))
	}
	column := 2 + longest + 4
	if width-column < 24 {
		column -= 2
	}
	// Stack the label above its value when there isn't room for two columns.
	stacked := width-column < 2
	if stacked {
		column = min(2, max(0, width-2))
	}
	var rows []string
	for _, field := range fields {
		value := strings.Map(func(r rune) rune {
			if unicode.IsControl(r) {
				return '�'
			}
			return r
		}, field.value)
		label := "  " + field.label
		valueColumn := column
		if field.label == "" {
			valueColumn = min(6, max(0, width-2))
			label = ""
			if valueColumn >= 2 {
				label = strings.Repeat(" ", valueColumn-2) + "• "
			}
		} else if stacked {
			rows = append(rows, palette.Paint("system_notice_label", resumeCell(field.label, width)))
			label = ""
		}
		for {
			part, rest := statusBreak(value, width-valueColumn)
			padding := strings.Repeat(" ", valueColumn-uniseg.StringWidth(label))
			rows = append(rows, palette.Paint("system_notice_label", label)+padding+palette.Paint("dim", resumeCell(part, width-valueColumn)))
			if rest == "" {
				break
			}
			label, value = "", rest
		}
	}
	return rows
}

// Keep the cursor at the first panel row so streaming output can erase
// the panel, write complete transcript lines, then repaint it below them.
func (t *Terminal) drawStatus(title string, fields []statusField, offset int) int {
	width, height, err := t.size()
	if err != nil || width < 2 || height < 4 {
		width, height = 80, 24
	}
	var palette syntax.Palette
	if t.colorEnabled() {
		palette = t.currentPalette(true)
	}
	rows := statusPanelRows(fields, width, palette)
	budget := max(1, height-10)
	header := min(2, budget-1)
	count := min(len(rows), budget-header)
	offset = max(0, min(offset, len(rows)-count))
	lines := make([]string, header)
	if header > 0 {
		lines[0] = palette.Paint("selected_completion", resumeCell(title, width))
	}
	lines = append(lines, rows[offset:offset+count]...)
	hint := "esc close"
	if count < len(rows) {
		hint = "↑↓ scroll     esc close"
	}
	if uniseg.StringWidth(hint) <= width {
		lines = append(lines, palette.Paint("dim", hint))
	}
	t.drawPanelAt(lines, 0, 0, width, height)
	return offset
}

func (t *Terminal) drawPanelAt(lines []string, row, column, width, height int) {
	frame := strings.Join(lines, "\r\n") + "\r"
	if up := len(lines) - 1 - row; up > 0 {
		frame += fmt.Sprintf("\x1b[%dA", up)
	}
	if column > 0 {
		frame += fmt.Sprintf("\x1b[%dC", column)
	}
	t.paintFrame(frame, row, width, height)
}
