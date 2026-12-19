package terminal

import (
	"fmt"
	"strings"
	"time"

	"github.com/rivo/uniseg"
	"gx/internal/gateway"
)

func codexWindow(seconds int64) string {
	switch {
	case seconds >= 86400 && seconds%86400 == 0:
		return fmt.Sprintf("%dd", seconds/86400)
	case seconds >= 3600 && seconds%3600 == 0:
		return fmt.Sprintf("%dh", seconds/3600)
	default:
		return fmt.Sprintf("%dm", seconds/60+min(1, seconds%60))
	}
}

func codexPlan(u *gateway.CodexUsage, width int, now time.Time) []string {
	plan := gateway.SafeLine(u.Plan)
	n := min(24, max(10, uniseg.StringWidth(plan)+2))
	spend := "not reached"
	if u.SpendLimitReached {
		spend = "reached"
	}
	header, data := usageCell("plan", n), usageCell(clipPanelText(plan, n-1), n)
	if width >= n+11 {
		header += fmt.Sprintf("%11s", "credits")
		data += fmt.Sprintf("%11s", clipPanelText(u.CreditLabel(), 10))
		if width >= n+25 {
			header += "   spend limit"
			data += fmt.Sprintf("%14s", spend)
		}
	}
	lines := []string{header, data}
	n = 5
	for _, l := range u.Limits {
		n = max(n, uniseg.StringWidth(gateway.SafeLine(l.Name)))
	}
	n = min(n, 32) + 2
	for _, l := range u.Limits {
		for _, w := range []*gateway.CodexWindow{l.Primary, l.Secondary} {
			if w == nil {
				continue
			}
			if len(lines) == 2 {
				lines = append(lines, "", usageCell("limit", n)+"window   used  resets")
			}
			reset := "-"
			if w.Reset != nil {
				reset = usageReset(time.UnixMilli(*w.Reset).Sub(now))
			}
			name := usageCell(clipPanelText(gateway.SafeLine(l.Name), n-2), n)
			lines = append(lines, fmt.Sprintf("%s%6s%6.0f%%  %s", name, codexWindow(w.Seconds), w.Used, reset))
		}
	}
	return lines
}

func usageTokens(v *uint64) string {
	if v == nil {
		return "-"
	}
	scale := uint64(1_000_000_000_000)
	for _, suffix := range "TBMK" {
		if *v >= scale {
			return fmt.Sprintf("%.1f%c", float64(*v)/float64(scale), suffix)
		}
		scale /= 1000
	}
	return fmt.Sprint(*v)
}

func codexProfileRows(p *gateway.CodexProfile, now time.Time, width int) (tokens, record, habits []string) {
	if p == nil {
		return
	}
	today := now.UTC().Unix() / 86400
	tokens = []string{"period        tokens"}
	for i, start := range []int64{today, today - 6, today - int64(now.UTC().Day()) + 1} {
		value := p.PeriodTokens(start, today)
		tokens = append(tokens, fmt.Sprintf("%-10s%10s", usagePeriods[i], usageTokens(value)))
	}
	tokens = append(tokens, fmt.Sprintf("lifetime  %10s", usageTokens(p.Lifetime)), "")
	if p.Peak != nil || p.Longest != nil || p.Streak != nil || p.Best != nil || p.Chats != nil {
		days := func(n *uint64) string {
			if n == nil {
				return "-"
			}
			return fmt.Sprintf("%dd", *n)
		}
		header, data := "record      ", "            "
		add := func(name, value string, n int) {
			header += fmt.Sprintf("%*s", n, name)
			data += fmt.Sprintf("%*s", n, value)
		}
		add("peak day", usageTokens(p.Peak), 11)
		if width >= 47 {
			longest := "-"
			if p.Longest != nil {
				m := *p.Longest / 60
				longest = fmt.Sprintf("%dm", m%60)
				if m >= 60 {
					longest = fmt.Sprintf("%dh %s", m/60, longest)
				}
			}
			add("longest chat", longest, 15)
		}
		if width >= 32 {
			add("streak", days(p.Streak), 9)
		}
		if width >= 71 {
			add("best streak", days(p.Best), 14)
		}
		if width >= 57 {
			chats := "-"
			if p.Chats != nil {
				chats = tokenCount(int64(*p.Chats))
			}
			add("chats", chats, 10)
		}
		record = []string{header, data, ""}
	}
	if p.Fast != nil || p.Reasoning != nil {
		fast, effort := "-", "-"
		if p.Fast != nil {
			fast = fmt.Sprintf("%.0f%%", *p.Fast)
		}
		if p.Reasoning != nil {
			effort = clipPanelText(gateway.SafeLine(*p.Reasoning), 7)
			if p.ReasonPercent != nil {
				effort += fmt.Sprintf(" %.0f%%", *p.ReasonPercent)
			}
		}
		header, data := "habits      ", "            "
		if width >= 36 {
			header += "   fast mode"
			data += fmt.Sprintf("%12s", fast)
		}
		habits = []string{header + "   reasoning", data + fmt.Sprintf("%12s", effort), ""}
	}
	return
}

func codexPercent(v float64) string {
	if v < 0.05 {
		return "<0.1%"
	}
	return fmt.Sprintf("%.1f%%", v)
}

func codexSurfaces(all, current []gateway.CodexShare, period string, width int) []string {
	if len(all) == 0 {
		return nil
	}
	head := usageCell("where ("+period+")", 16)
	data := strings.Repeat(" ", 16)
	for _, c := range all {
		name := gateway.SafeLine(c.Model)
		n := max(5, uniseg.StringWidth(name)) + 3
		if uniseg.StringWidth(head)+n > width {
			break
		}
		value := "-"
		for _, s := range current {
			if s.Model == c.Model {
				value = codexPercent(s.Percent)
				break
			}
		}
		head += strings.Repeat(" ", n-uniseg.StringWidth(name)) + name
		data += fmt.Sprintf("%*s", n, value)
	}
	return []string{head, data, ""}
}

func (p *usagePanel) codexModels(shares []gateway.CodexShare, slots, n int, empty string) []string {
	lines := []string{usageCell("model", n) + "  speed     share"}
	if len(shares) == 0 {
		lines = append(lines, "  "+empty)
	}
	count := len(shares)
	if count > slots {
		count = slots - 1
	}
	p.first = min(p.first, len(shares)-count)
	var rest float64
	for i, m := range shares {
		if i < p.first || i >= p.first+count {
			rest += m.Percent
			continue
		}
		lines = append(lines, fmt.Sprintf("%s  %s%7s", usageCell(gateway.SafeLine(m.Model), n), usageCell(gateway.SafeLine(m.Speed), 8), codexPercent(m.Percent)))
	}
	if count < len(shares) {
		arrow := "↓"
		if p.first+count == len(shares) {
			arrow = "↑"
		}
		lines = append(lines, fmt.Sprintf("%s%7s", usageCell(fmt.Sprintf("%s %d more", arrow, len(shares)-count), n+10), codexPercent(rest)))
	}
	for len(lines) < slots+2 {
		lines = append(lines, "")
	}
	return lines
}

func (p *usagePanel) codexRows(width, height int, now time.Time) ([]string, int, int) {
	width = max(1, width-1)
	available := max(1, height-3)
	if len(p.query.text) > 0 {
		available = max(1, available-1)
	}
	r, u := p.report, p.report.Codex
	period := usagePeriods[p.index]
	label := "codex (ChatGPT)"
	help := usageHint(width, "ctrl+r refresh     esc close", "ctrl+r  esc")
	if p.reply != nil {
		r.Status = "fetching"
	}
	status := usageStatus(r, now)
	var tokens, models, where, record, habits, plan []string
	title := ""
	if u != nil {
		if u.Profile != nil && u.Profile.Name != nil {
			label += ", " + gateway.SafeLine(*u.Profile.Name)
		}
		plan = codexPlan(u, width, now)
		tokens, record, habits = codexProfileRows(u.Profile, now, width)
		slots, n := 0, 8
		var matches []gateway.CodexShare
		empty := "No matching models"
		if u.Breakdown != nil {
			help = usageHint(width, "↑↓ navigate     tab period     ctrl+r refresh     esc close", "↑↓ move  tab period  ctrl+r  esc", "tab  ctrl+r  esc")
			all, surfaces := u.ActivityShares("all", now)
			for _, m := range all {
				n = max(n, uniseg.StringWidth(gateway.SafeLine(m.Model)))
			}
			n = max(8, min(n, width-17))
			query := []rune(strings.ToLower(string(p.query.text)))
			// Reserve the same model rows and surface columns in all periods.
			for i, name := range usagePeriods {
				shares, current := u.ActivityShares(name, now)
				slots = max(slots, len(shares), 1)
				if i != p.index {
					continue
				}
				where = codexSurfaces(surfaces, current, period, width)
				if len(shares) == 0 {
					empty = "no Codex usage reported " + [...]string{"today", "in the last 7 days", "this month"}[i]
				}
				for _, m := range shares {
					if usageMatch(m.Model, query) {
						matches = append(matches, m)
					}
				}
			}
			tabs := usagePeriods
			tabs[p.index] = "[" + period + "]"
			title = fmt.Sprintf("Usage %d  %s", len(matches), strings.Join(tabs[:], "  "))
			if len(title)+2+uniseg.StringWidth(status) > width {
				title = fmt.Sprintf("Usage %d  [%s]", len(matches), period)
			}
		}
		// Keep plan and reset windows visible before optional activity sections.
		room := available - 2 - len(plan) - len(tokens) - len(habits) - len(record) - len(where)
		if slots > 0 {
			room -= slots + 2
		}
		for _, section := range []*[]string{&habits, &record, &where} {
			if room < 0 {
				room += len(*section)
				*section = nil
			}
		}
		if slots > 0 {
			slots = min(slots, max(2, slots+min(0, room)))
			if len(tokens)+len(plan)+slots+4 > available {
				tokens = nil
			}
			if len(plan)+slots+4 <= available {
				models = p.codexModels(matches, slots, n, empty)
			}
		}
		if len(tokens)+len(plan)+2 > available {
			tokens = nil
		}
	} else if r.Status == "fetching" {
		plan = []string{"  fetching usage from ChatGPT"}
	}
	header := usageHeading(title, label, status, width)
	lines := []string{header}
	if len(plan)+1 < available {
		lines = append(lines, "")
	}
	for _, section := range [][]string{tokens, models, where, record, habits, plan} {
		lines = append(lines, section...)
	}
	lines = lines[:min(available, len(lines))]
	row, col := 0, 0
	if len(p.query.text) > 0 {
		text, back := p.query.viewport(max(0, width-2))
		row, col = len(lines), min(width, 2+uniseg.StringWidth(text)-back)
		lines = append(lines, "┃ "+text)
	}
	lines = append(lines, help)
	clipPanelLines(lines, width)
	return lines, row, col
}

func usageHeading(title, label, status string, width int) string {
	if title == "" {
		title = "Usage: "
		room := width - len(title) - uniseg.StringWidth(status) - 2
		if room > 0 && uniseg.StringWidth(label) > room {
			label = clipPanelText(label, room-1) + "…"
		}
		title += label
	} else if status != "" {
		room := width - uniseg.StringWidth(title) - uniseg.StringWidth(status) - 5
		if label != "" && room >= min(8, uniseg.StringWidth(label)) {
			if uniseg.StringWidth(label) > room {
				label = clipPanelText(label, room-1) + "…"
			}
			status = label + " · " + status
		}
	} else {
		status = label
	}
	if status == "" {
		return title
	}
	return title + strings.Repeat(" ", max(2, width-uniseg.StringWidth(title)-uniseg.StringWidth(status))) + status
}
