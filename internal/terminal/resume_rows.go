package terminal

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/rivo/uniseg"
	"gx/internal/filelock"
	"gx/internal/gateway"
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

func (p *sessionPicker) resumeRows(width, height int, palette syntax.Palette, now time.Time) []string {
	if width < 1 || height < 1 {
		return nil
	}
	if len(p.items) == 0 {
		return []string{palette.Paint("dim", skillCell("No sessions found.", width))}
	}
	rows := make([]string, 0, height)
	if height > 1 && p.resumeFailure != "" {
		rows = append(rows, palette.Paint("tool_stderr", skillCell(p.resumeFailure, width)))
	}
	available := height - len(rows)
	showMore := p.hasMoreSessions() && available > 1
	if showMore {
		available--
	}
	capacity := min(len(p.items), available)
	p.resumeFirst = min(p.resumeFirst, p.selected, len(p.items)-capacity)
	p.resumeFirst = max(p.resumeFirst, p.selected-capacity+1)
	for i := p.resumeFirst; i < p.resumeFirst+capacity; i++ {
		s := p.items[i].savedSession
		title := gateway.SafeLine(s.Title)
		unit := "turns"
		if s.Turns == 1 {
			unit = "turn"
		}
		meta := fmt.Sprintf("%s · %s · %d %s", gateway.SafeLine(filepath.Base(resumeWorkspace(s))), resumeAge(now.Sub(time.UnixMilli(s.Updated))), s.Turns, unit)
		room := width - uniseg.StringWidth(meta) - 3
		row := skillCell(title, width)
		if i == p.selected && height == 1 && p.resumeFailure != "" {
			const suffix = " · retry"
			row = skillCell(title, width-uniseg.StringWidth(suffix)) + skillCell(suffix, width)
		} else if room >= 12 {
			row = skillCell(title, room)
			row += strings.Repeat(" ", room-uniseg.StringWidth(row)+3) + meta
		}
		style := "dim"
		if i == p.selected {
			style = "selected_completion"
		}
		rows = append(rows, palette.Paint(style, row))
	}
	if showMore {
		rows = append(rows, palette.Paint("dim", skillCell("↓ Load more", width)))
	}
	return rows
}
