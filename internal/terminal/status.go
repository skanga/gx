package terminal

import (
	"cmp"
	"fmt"
	"gx/internal/profile"
	"runtime/debug"
	"strconv"
	"strings"
	"unicode"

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
	limit := "unlimited"
	if n := t.Agent.Workspace.MaxAgentSteps; n > 0 {
		limit = strconv.FormatUint(n, 10)
	}
	requested := "not requested"
	if t.ultrafastMode() {
		requested = "requested"
	}
	channel := cmp.Or(t.Build.Channel, "stable")
	updates, err := profile.SavedUpdateChannel(t.Storage)
	if err != nil {
		updates = "unavailable"
	}
	build := channel
	if r := t.Build.Revision; r != "" {
		build += " · " + r[:min(len(r), 12)]
	}
	mode := t.Agent.PermissionMode()
	if mode == "full-access" {
		mode = "full access"
	}
	return append(fields, statusField{"Permissions", mode}, statusField{"Workspace", t.launchDirectory()}, statusField{"Turns", strconv.Itoa(s.TurnCount())}, statusField{"Session grants", strconv.Itoa(len(t.Agent.SessionGrants()))}, statusField{"Step limit", limit}, statusField{"Ultrafast", requested}, statusField{"Updates", cmp.Or(updates, channel)}, statusField{"Build", build})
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
func (t *Terminal) drawStatus(fields []statusField, offset int) int {
	width, height, err := t.size()
	if err != nil || width < 2 || height < 4 {
		width, height = 80, 24
	}
	rows := statusRows(fields, width)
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
