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
	"gx/internal/session"
	"gx/internal/syntax"
)

func resumeFailureText(err error) string {
	switch {
	case errors.Is(err, session.ErrSessionUpdating):
		return "This session is being updated. Wait a moment, then press enter to retry."
	case errors.Is(err, filelock.ErrBusy):
		return "This session is open in another gx. Close it there, then press enter to retry."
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

func (item *pickerItem) resumeFields(now time.Time) resumeFields {
	s := item.savedSession
	unit := "turns"
	if s.Turns == 1 {
		unit = "turn"
	}
	return resumeFields{
		title:     resumeLabel(s.Title),
		workspace: resumeLabel(filepath.Base(resumeWorkspace(s))),
		age:       resumeAge(now.Sub(time.UnixMilli(s.Updated))),
		turns:     fmt.Sprintf("%d %s", s.Turns, unit),
	}
}

type resumeColumns struct {
	measured, title, workspace, age, turns int
	at, expires                            time.Time
}

// The labels change every minute, but their widths only change at these
// boundaries (now, 1m, 10m, 1h, 10h, 1d, 10d, ...).
func resumeAgeColumn(elapsed time.Duration) (width int, until time.Duration) {
	const day = 24 * time.Hour
	switch {
	case elapsed < time.Minute:
		return len("now"), time.Minute - max(0, elapsed)
	case elapsed < 10*time.Minute:
		return len("1m"), 10*time.Minute - elapsed
	case elapsed < time.Hour:
		return len("10m"), time.Hour - elapsed
	case elapsed < 10*time.Hour:
		return len("1h"), 10*time.Hour - elapsed
	case elapsed < day:
		return len("10h"), day - elapsed
	}
	days := elapsed / day
	width = len("1d")
	for next := time.Duration(10); next <= 100000; next *= 10 {
		if days < next {
			return width, next*day - elapsed
		}
		width++
	}
	// time.Duration saturates before a seven-digit day count.
	return width, day
}

// Pages extend the same ordered prefix until a new query, scope or catalog
// resets it. Only the age column can change while scrolling that prefix.
func (p *sessionPicker) measureResumeColumns(now time.Time) resumeColumns {
	c := &p.resumeColumns
	if c.measured > len(p.items) {
		*c = resumeColumns{}
	}
	start := c.measured
	if now.Before(c.at) || !now.Before(c.expires) {
		start = 0
		c.age = 0
		c.expires = now.Add(24 * time.Hour)
	}
	for i := start; i < len(p.items); i++ {
		item := &p.items[i]
		elapsed := now.Sub(time.UnixMilli(item.savedSession.Updated))
		width, until := resumeAgeColumn(elapsed)
		c.age = max(c.age, width)
		if next := now.Add(until); next.Before(c.expires) {
			c.expires = next
		}
		if i < c.measured {
			continue
		}
		f := item.resumeFields(now)
		c.title = max(c.title, displaywidth.Width(f.title))
		c.workspace = max(c.workspace, displaywidth.Width(f.workspace))
		c.turns = max(c.turns, len(f.turns))
	}
	c.measured, c.at = len(p.items), now
	return *c
}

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
	cols := p.measureResumeColumns(now)
	titleWidth, workspaceWidth, ageWidth, turnsWidth := cols.title, cols.workspace, cols.age, cols.turns
	const gap = 4
	room := width - 1 - len(indent) - gap - workspaceWidth - ageWidth - turnsWidth - 6
	for i := p.resumeFirst; i < p.resumeFirst+capacity; i++ {
		fields := p.items[i].resumeFields(now)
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
