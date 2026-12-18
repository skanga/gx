package terminal

import (
	"context"
	"fmt"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/rivo/uniseg"
	"gx/internal/gateway"
	"gx/internal/localtime"
	"gx/internal/provider"
)

var usagePeriods = [...]string{"today", "7d", "month"}

type usagePanel struct {
	open, detail    bool
	index, selected int
	query           string
	report          gateway.UsageReport
	identity        [32]byte
	started         time.Time
	reply           <-chan gateway.UsageReport
	cancel          context.CancelFunc
	timer           *time.Timer
	tick            <-chan time.Time
}

func (p *usagePanel) close() {
	p.open, p.detail = false, false
	p.query, p.selected = "", 0
	if p.cancel != nil {
		p.cancel()
		p.cancel = nil
	}
	if p.reply != nil {
		p.started = time.Time{}
	}
	p.reply = nil
	if p.timer != nil {
		p.timer.Stop()
		p.timer = nil
	}
	p.tick = nil
}
func (p *usagePanel) refresh(ctx context.Context, c *provider.Client, force bool) {
	id := c.UsageIdentity()
	if p.identity != id {
		p.close()
		*p = usagePanel{index: 2, identity: id}
	}
	p.open = true
	if p.reply != nil {
		return
	}
	now := time.Now()
	if !p.started.IsZero() && now.UTC().Format(time.DateOnly) != p.started.UTC().Format(time.DateOnly) {
		p.report = p.report.DashboardSnapshot(gateway.UsageReport{}, now)
		force = true
	}
	if force || p.started.IsZero() || now.Before(p.started) || now.Sub(p.started) >= time.Minute {
		p.started = now
		ctx, p.cancel = context.WithCancel(ctx)
		ch := make(chan gateway.UsageReport, 1)
		p.reply = ch
		period := usagePeriods[p.index]
		go func() {
			send := func(r gateway.UsageReport) {
				select {
				case ch <- r:
				case <-ctx.Done():
				}
			}
			send(c.Usage(ctx, period, send))
		}()
	}
	if p.timer != nil {
		p.timer.Stop()
	}
	p.timer = time.NewTimer(max(time.Millisecond, time.Until(p.started.Add(15*time.Minute))))
	p.tick = p.timer.C
}
func usageMatch(name, query string) bool {
	r := []rune(strings.ToLower(query))
	i := 0
	for _, v := range strings.ToLower(name) {
		if i == len(r) {
			break
		}
		if v == r[i] {
			i++
		}
	}
	return i == len(r)
}

type usageRow struct {
	gateway.ModelUsage
	share *gateway.CodexShare
}

func (p *usagePanel) models(r gateway.UsageReport) []usageRow {
	var rows []usageRow
	if r.Codex != nil {
		for _, m := range r.Codex.ModelShares(r.Period, time.Now()) {
			if usageMatch(m.Model+" "+m.Speed, p.query) {
				rows = append(rows, usageRow{gateway.ModelUsage{Model: m.Model}, &m})
			}
		}
	} else {
		for _, m := range r.Models {
			if usageMatch(m.Model, p.query) {
				rows = append(rows, usageRow{ModelUsage: m})
			}
		}
	}
	return rows
}
func (p *usagePanel) input(ev inputEvent) (close, refresh bool) {
	if ev.pasted {
		if !p.detail {
			for _, r := range ev.line {
				if len(p.query)+utf8.RuneLen(r) > 256 {
					break
				}
				if unicode.IsPrint(r) {
					p.query += string(r)
				}
			}
			p.selected = 0
		}
		return false, false
	}
	switch ev.key {
	case 4:
		return true, false
	case 3:
		if p.query == "" {
			return true, false
		}
		// Keep the same model and speed selected when the filter is cleared.
		report := p.report.ForPeriod(usagePeriods[p.index])
		filtered := p.models(report)
		index := p.selected
		p.query, p.selected = "", 0
		if index >= 0 && index < len(filtered) {
			target := filtered[index]
			for i, row := range p.models(report) {
				if row.Model == target.Model && (target.share == nil || row.share.Speed == target.share.Speed) {
					p.selected = i
					break
				}
			}
		}
	case 27:
		if p.detail {
			p.detail = false
		} else {
			return true, false
		}
	case 18:
		return false, true
	case '\t', backTab, right, left:
		if p.query != "" && (ev.key == left || ev.key == right) {
			return false, false
		}
		delta := 1
		if ev.key == left || ev.key == backTab {
			delta = -1
		}
		p.index = (p.index + delta + len(usagePeriods)) % len(usagePeriods)
		p.selected = 0
		p.detail = false
	case down, selectDown, pageDown, selectPageDown:
		p.selected++
	case up, selectUp, pageUp, selectPageUp:
		p.selected = max(0, p.selected-1)
	case '\r', '\n':
		p.detail = len(p.models(p.report.ForPeriod(usagePeriods[p.index]))) > 0
	case 8, 127:
		if !p.detail && p.query != "" {
			_, n := utf8.DecodeLastRuneInString(p.query)
			p.query = p.query[:len(p.query)-n]
			p.selected = 0
		}
	default:
		if !p.detail && ev.key >= 32 && ev.key <= utf8.MaxRune && unicode.IsPrint(rune(ev.key)) && len(p.query)+utf8.RuneLen(rune(ev.key)) <= 256 {
			p.query += string(rune(ev.key))
			p.selected = 0
		}
	}
	return false, false
}
func (p *usagePanel) lines(width, height int) []string {
	period := usagePeriods[p.index]
	r := p.report.ForPeriod(period)
	rows := p.models(r)
	p.selected = max(0, min(p.selected, len(rows)-1))
	tabs := usagePeriods
	tabs[p.index] = "[" + period + "]"
	label := gateway.SafeLine(r.Label)
	if r.Source == "grok" {
		label = "Grok (xAI)"
	}
	if r.Source == "chatgpt" {
		label = "codex (ChatGPT)"
		if r.Codex != nil && r.Codex.Profile != nil && r.Codex.Profile.Name != nil {
			label += ", " + gateway.SafeLine(*r.Codex.Profile.Name)
		}
	}
	if p.reply != nil {
		if r.Status == "fetching" {
			label += " · updating…"
		} else {
			label += " · fetching"
		}
	} else if r.Fetched != nil {
		age := time.Since(time.UnixMilli(*r.Fetched))
		if age >= 0 && age < time.Minute {
			label += " · updated just now"
		} else {
			label += " · updated " + localtime.Format(*r.Fetched, "15:04 MST")
		}
	}
	lines := []string{fmt.Sprintf("Usage %d  %s     %s", len(rows), strings.Join(tabs[:], "  "), label)}
	if !p.detail {
		lines = append(lines, usageSummary(r)...)
	}
	if r.Status == "fetching" && !r.HasPeriod(period) {
		lines = append(lines, "fetching "+period+" usage…")
	}
	if p.query != "" {
		lines = append(lines, "┃ "+p.query)
	}
	if p.detail && len(rows) > 0 {
		m := rows[p.selected]
		v := m.Totals
		lines = append(lines, fmt.Sprintf("model %d of %d", p.selected+1, len(rows)), gateway.SafeLine(m.Model))
		if m.share != nil {
			lines = append(lines, fmt.Sprintf("%s · %.1f%% of usage", gateway.SafeLine(m.share.Speed), m.share.Percent))
		} else {
			lines = append(lines, fmt.Sprintf("spend $%.4f    requests %d", v.Spend, v.Requests), fmt.Sprintf("input %d    output %d", v.Input, v.Output), fmt.Sprintf("cache read %d    cache write %d    reasoning %d", v.Read, v.Write, v.Reasoning))
			lines = append(lines, "perf     cache hit   p90 ttft   tok/s   errors")
			for _, period := range usagePeriods {
				perf := r.Performance(period, m.Model)
				lines = append(lines, fmt.Sprintf("%-7s  %8s  %8s  %6s  %6s", period, usageAverage(perf.Hit, perf.Requests, "%"), usageAverage(perf.TTFT, perf.TTFTRequests, "ms"), usageAverage(perf.TPS, perf.TPSRequests, ""), usageAverage(perf.Errors, perf.Requests, "%")))
			}
		}
	} else if len(rows) > 0 {
		lines = append(lines, "  model")
		count := min(len(rows), min(10, max(1, height-len(lines)-4)))
		start := max(0, p.selected-count+1)
		for i, m := range rows[start : start+count] {
			marker := "  "
			if start+i == p.selected {
				marker = "> "
			}
			if m.share != nil {
				lines = append(lines, fmt.Sprintf("%s%s  %s  %.1f%%", marker, gateway.SafeLine(m.Model), gateway.SafeLine(m.share.Speed), m.share.Percent))
			} else {
				lines = append(lines, fmt.Sprintf("%s%s  $%.4f  %d requests", marker, gateway.SafeLine(m.Model), m.Totals.Spend, m.Totals.Requests))
			}
		}
		if len(rows) > count {
			lines = append(lines, fmt.Sprintf("%d more", len(rows)-count))
		}
	}
	help := "↑↓ navigate     tab period     enter detail     ctrl+r refresh     esc close"
	if width < 75 {
		help = "↑↓ move  tab period  enter detail  ctrl+r  esc"
	}
	if p.detail {
		help = "↑↓ navigate     ctrl+r refresh     esc back"
	}
	lines = append(lines[:min(len(lines), max(1, height-3))], help)
	clipPanelLines(lines, width-1)
	return lines
}

func clipPanelLines(lines []string, width int) {
	for i, line := range lines {
		lines[i] = clipPanelText(line, width)
	}
}

// Clip at a grapheme boundary so wide characters do not move the next column.
func clipPanelText(line string, width int) string {
	if strings.Contains(line, "\x1b]8;") {
		return clipStyledRow(line, width)
	}
	g := uniseg.NewGraphemes(line)
	for g.Next() {
		width -= g.Width()
		if width < 0 {
			start, _ := g.Positions()
			return line[:start]
		}
	}
	return line
}
func usageSummary(r gateway.UsageReport) []string {
	var lines []string
	if r.Source == "chatgpt" || r.Source == "grok" || r.Status == "failed" && !r.HasRows("today") && !r.HasRows("7d") && !r.HasRows("month") || r.Status == "unavailable" {
		for _, line := range strings.Split(strings.TrimSpace(r.Text()), "\n")[1:] {
			if strings.HasPrefix(line, "By model") || strings.HasPrefix(line, "- ") && r.Source != "chatgpt" {
				break
			}
			if strings.HasPrefix(line, "Share by model") {
				continue
			}
			if line != "" {
				lines = append(lines, line)
			}
		}
	} else if r.Status != "" {
		if r.Status == "failed" && r.Reason != nil {
			if parts := strings.SplitN(r.Text(), "\n", 3); len(parts) > 1 {
				lines = append(lines, parts[1])
			}
		}
		lines = append(lines, "period       spend     requests     tokens")
		for _, name := range usagePeriods {
			if !r.HasRows(name) {
				lines = append(lines, fmt.Sprintf("%-7s   -          -     -", name))
				continue
			}
			v := r.ForPeriod(name).Totals
			lines = append(lines, fmt.Sprintf("%-7s   $%-10.4f %d     %d", name, v.Spend, v.Requests, v.Total))
		}
		if r.Budget != nil {
			lines = append(lines, fmt.Sprintf("Budget  $%.2f of $%.2f", r.Budget.Spent, r.Budget.Limit))
		}
	}
	return lines
}
func usageAverage(sum float64, count uint64, suffix string) string {
	if count == 0 {
		return "-"
	}
	value := sum / float64(count)
	if suffix == "%" {
		value = min(100, value)
	}
	return fmt.Sprintf("%.1f%s", value, suffix)
}
func (t *Terminal) drawUsage(p *usagePanel) {
	w, h, err := t.size()
	if err != nil || w < 2 || h < 4 {
		w, h = 80, 24
	}
	t.drawPanelAt(p.lines(w, h), 0, 0, w, h)
}
