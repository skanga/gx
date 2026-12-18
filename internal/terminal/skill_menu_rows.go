package terminal

import (
	"fmt"
	"strings"

	"github.com/rivo/uniseg"

	"gx/internal/gateway"
	"gx/internal/syntax"
	"gx/internal/workspace"
)

func skillScopeLabel(skill workspace.Skill) string {
	if skill.ModName != "" {
		return gateway.SafeLine(skill.MenuSource)
	}
	source := skillSource(skill)
	if source == "Workspace" {
		source = "gx"
	}
	scope, _, _ := strings.Cut(skill.MenuSource, " ")
	switch scope {
	case "global":
		return source + " · Global"
	case "workspace":
		return source + " · Workspace"
	default:
		return gateway.SafeLine(skill.MenuSource)
	}
}

func skillCell(text string, width int) string {
	if width <= 0 {
		return ""
	}
	if uniseg.StringWidth(text) <= width {
		return text
	}
	return clipPanelText(text, width-1) + "…"
}

type skillMenuRow struct{ name, scope string }

type skillMenuLayout struct {
	items                        []skillMenuRow
	first, nameWidth, scopeWidth int
}

func (m *skillMenuLayout) reset() {
	m.items = m.items[:0]
	m.nameWidth, m.scopeWidth = 0, 0
}

func (m *skillMenuLayout) add(s workspace.Skill) {
	row := skillMenuRow{gateway.SafeLine(s.Name), skillScopeLabel(s)}
	m.items = append(m.items, row)
	m.nameWidth = max(m.nameWidth, uniseg.StringWidth(row.name))
	m.scopeWidth = max(m.scopeWidth, uniseg.StringWidth(row.scope))
}

func (p *inlineSkills) rows(width, height int, palette syntax.Palette) []string {
	if p == nil || p.dismissed || !p.anyMatches {
		return nil
	}
	return p.layout.rows(width, height, palette, p.source, p.selected, true)
}

func (m *skillMenuLayout) rows(width, height int, palette syntax.Palette, source, selected int, hasSkills bool) []string {
	if width <= 0 || height <= 0 {
		return nil
	}
	total := len(m.items)
	rows := make([]string, height)
	top := 0
	if height > 2 {
		top = 2
		rows[0] = palette.Paint("dim", skillCell("skills", width))
		const headerWidth = len("skills   <  >")
		if width > headerWidth {
			rows[0] += "   " + palette.Paint("selected_completion", "< "+skillCell(skillSources[source], width-headerWidth)+" >")
		}
	}
	indent := ""
	if width > 2 {
		indent = "  "
	}
	room := width - len(indent)
	if total == 0 {
		message := "no matching skills."
		if !hasSkills {
			message = "no skills."
			if top+1 < height {
				rows[top+1] = palette.Paint("dim", indent+skillCell("add one to ~/.gx/skills.", room))
			}
		}
		rows[top] = palette.Paint("dim", indent+skillCell(message, room))
		return rows
	}
	count := height - top
	if total > count && count > 1 {
		count--
	}
	count = min(count, total)
	m.first = max(0, min(m.first, selected, total-count))
	m.first = max(m.first, selected-count+1)
	gap := max(2, min(6, room-m.nameWidth-m.scopeWidth))
	for i, row := range m.items[m.first : m.first+count] {
		name := skillCell(row.name, room)
		line := indent + name
		if rest := room - m.nameWidth - gap; rest > 0 {
			line += strings.Repeat(" ", m.nameWidth-uniseg.StringWidth(name)+gap) + skillCell(row.scope, rest)
		}
		slot := "dim"
		if i+m.first == selected {
			slot = "selected_completion"
			// Color-free terminals still need an indication of the selected row.
			if style, _ := palette.Style(slot, "", ""); style == "" && indent != "" {
				line = "❯ " + line[len(indent):]
			}
		}
		rows[top+i] = palette.Paint(slot, line)
	}
	if more := total - m.first - count; more > 0 && top+count < height {
		rows[top+count] = palette.Paint("dim", indent+skillCell(fmt.Sprintf("↓ %d more", more), room))
	}
	return rows
}

func (p *sessionPicker) skillRows(width, height int, palette syntax.Palette) []string {
	return p.skillLayout.rows(width, height, palette, p.skillSource, p.selected, len(p.all) > 0)
}
