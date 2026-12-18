package terminal

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"gx/internal/displaywidth"
	"gx/internal/filelock"
	"gx/internal/model"
	"gx/internal/provider"
	"gx/internal/syntax"
)

func resumeFailureText(err error) string {
	switch {
	case errors.Is(err, filelock.ErrBusy):
		return "This session is open in another gx. Close it there, then press Enter to retry."
	case errors.Is(err, provider.ErrConnectionChanged):
		return "This session's custom connection changed in settings. Change it back, or start a new session."
	case errors.Is(err, provider.ErrConnectionRemoved):
		return "This session's custom connection is no longer in settings. Add it back, or start a new session."
	default:
		return "Unable to resume this session."
	}
}

func resumeAge(elapsed time.Duration) string {
	switch {
	case elapsed < time.Minute:
		return "now"
	case elapsed < time.Hour:
		return fmt.Sprintf("%dm", elapsed/time.Minute)
	case elapsed < 24*time.Hour:
		return fmt.Sprintf("%dh", elapsed/time.Hour)
	default:
		return fmt.Sprintf("%dd", elapsed/(24*time.Hour))
	}
}

func resumeLabel(text string) string {
	words := strings.FieldsFunc(text, func(r rune) bool { return r == ' ' || r >= '\t' && r <= '\r' })
	return model.SafeTitleText(strings.Join(words, " "), 4096)
}

func resumeCell(text string, width int) string {
	if width <= 0 {
		return ""
	}
	if displaywidth.Width(text) <= width {
		return text
	}
	return displaywidth.Prefix(text, width-1) + "…"
}

type resumeFields struct{ title, workspace, age, turns string }

func (p *sessionPicker) resumeMenuRows(width, height int, palette syntax.Palette, now time.Time) []string {
	if height <= 1 || width <= 0 {
		return p.resumeRows(width, height, palette, now)
	}
	scopes := []string{"Current workspace", "All workspaces"}
	active := 0
	if p.allWorkspaces {
		active = 1
	}
	scopes[active] = "[" + scopes[active] + "]"
	heading := fmt.Sprintf("Sessions %d", len(p.items))
	if displaywidth.Width(heading+"  "+strings.Join(scopes, "  ")) > width {
		heading = palette.Paint("selected_completion", displaywidth.Prefix(heading+"  "+scopes[active], width))
	} else {
		heading = palette.Paint("selected_completion", heading)
		for i, scope := range scopes {
			style := "dim"
			if i == active {
				style = "selected_completion"
			}
			heading += "  " + palette.Paint(style, scope)
		}
	}
	rows := []string{heading}
	if height > 2 && p.resumeFailure == "" {
		rows = append(rows, "")
	}
	return append(rows, p.resumeRows(width, height-len(rows), palette, now)...)
}

func (p *sessionPicker) resumeRows(width, height int, palette syntax.Palette, now time.Time) []string {
	if width < 1 || height < 1 {
		return nil
	}
	indent := ""
	if width > 4 {
		indent = "  "
	}
	if len(p.items) == 0 {
		return []string{indent + palette.Paint("dim", resumeCell(p.resumeStateText(), width-len(indent)))}
	}
	rows := make([]string, 0, height)
	if height > 1 && p.resumeFailure != "" {
		rows = append(rows, indent+palette.Paint("tool_stderr", resumeCell(p.resumeFailure, width-len(indent))))
	}
	available := height - len(rows)
	more, style := "↓ Load more", "dim"
	if p.loadingMoreSessions() {
		more = "↓ Loading more…"
	}
	focus := p.selected
	if p.onLoadingRow() {
		style = "selected_completion"
		focus--
		if available == 1 {
			return append(rows, indent+palette.Paint(style, resumeCell(more, width-len(indent))))
		}
	}
	showMore := (p.hasMoreSessions() || p.loadingMoreSessions()) && available > 1
	if showMore {
		available--
	}
	capacity := min(len(p.items), available)
	p.resumeFirst = min(p.resumeFirst, focus, len(p.items)-capacity)
	p.resumeFirst = max(p.resumeFirst, focus-capacity+1)
	// Measure all loaded matches so the metadata stays aligned as the window scrolls.
	visible := make([]resumeFields, 0, capacity)
	var titleWidth, workspaceWidth, ageWidth, turnsWidth int
	for i, item := range p.items {
		s := item.savedSession
		unit := "turns"
		if s.Turns == 1 {
			unit = "turn"
		}
		fields := resumeFields{
			title:     resumeLabel(s.Title),
			workspace: resumeLabel(filepath.Base(resumeWorkspace(s))),
			age:       resumeAge(now.Sub(time.UnixMilli(s.Updated))),
			turns:     fmt.Sprintf("%d %s", s.Turns, unit),
		}
		titleWidth = max(titleWidth, displaywidth.Width(fields.title))
		workspaceWidth = max(workspaceWidth, displaywidth.Width(fields.workspace))
		ageWidth = max(ageWidth, len(fields.age))
		turnsWidth = max(turnsWidth, len(fields.turns))
		if i >= p.resumeFirst && i < p.resumeFirst+capacity {
			visible = append(visible, fields)
		}
	}
	const gap = 4
	room := width - 1 - len(indent) - gap - workspaceWidth - ageWidth - turnsWidth - 6
	for index, fields := range visible {
		i := p.resumeFirst + index
		row := resumeCell(fields.title, width-len(indent))
		if p.openingID != "" && p.items[i].id == p.openingID {
			marker := "  Opening…"
			if p.openingLit {
				marker = "• Opening…"
			}
			budget := width - len(indent)
			if room >= 12 {
				col := min(60, titleWidth, room)
				title := resumeCell(fields.title, col)
				row = title + strings.Repeat(" ", col-displaywidth.Width(title)+gap) + marker
			} else if remaining := budget - 1 - displaywidth.Width(marker); remaining >= 0 {
				row = resumeCell(fields.title, remaining) + " " + marker
			}
		} else if i == p.selected && height == 1 && p.resumeFailure != "" {
			const suffix = " · retry"
			row = resumeCell(fields.title, width-len(indent)-displaywidth.Width(suffix)) + resumeCell(suffix, width-len(indent))
		} else if room >= 12 {
			col := min(60, titleWidth, room)
			title := resumeCell(fields.title, col)
			row = title + strings.Repeat(" ", col-displaywidth.Width(title)+gap) + fields.workspace +
				strings.Repeat(" ", workspaceWidth-displaywidth.Width(fields.workspace)) + " · " +
				strings.Repeat(" ", ageWidth-len(fields.age)) + fields.age + " · " + fields.turns
		}
		style := "dim"
		if i == p.selected {
			style = "selected_completion"
		}
		rows = append(rows, indent+palette.Paint(style, row))
	}
	if showMore {
		rows = append(rows, indent+palette.Paint(style, resumeCell(more, width-len(indent))))
	}
	return rows
}
