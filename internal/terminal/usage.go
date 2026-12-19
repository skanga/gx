package terminal

import (
	"context"
	"strings"
	"time"
	"unicode"

	"github.com/rivo/uniseg"
	"gx/internal/gateway"
	"gx/internal/provider"
	"gx/internal/syntax"
)

var usagePeriods = [...]string{"today", "7d", "month"}

type usagePanel struct {
	highlight              int
	open, detail           bool
	index, selected, first int
	query                  composer
	report                 gateway.UsageReport
	identity               [32]byte
	started                time.Time
	reply                  <-chan gateway.UsageReport
	cancel                 context.CancelFunc
	timer                  *time.Timer
	tick                   <-chan time.Time
}

func (p *usagePanel) close() {
	p.open, p.detail = false, false
	p.query, p.selected, p.first = composer{}, 0, 0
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
func usageMatch(name string, r []rune) bool {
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

func (p *usagePanel) models(r gateway.UsageReport) []gateway.ModelUsage {
	var rows []gateway.ModelUsage
	query := []rune(strings.ToLower(string(p.query.text)))
	for _, m := range r.Models {
		if usageMatch(m.Model, query) {
			rows = append(rows, m)
		}
	}
	return rows
}

// Keep the selected model through a refresh even when spend reorders
// the rows. Codex has no selection and retains its scroll position.
func (p *usagePanel) replace(report gateway.UsageReport) {
	period := usagePeriods[p.index]
	old := p.models(p.report.ForPeriod(period))
	p.report = report
	if report.Codex != nil {
		p.detail = false
		return
	}
	rows := p.models(report.ForPeriod(period))
	if p.selected < len(old) {
		for i, m := range rows {
			if m.Model == old[p.selected].Model {
				p.selected = i
				return
			}
		}
	}
	p.selected = min(p.selected, max(0, len(rows)-1))
	p.detail = false
}

func (p *usagePanel) editQuery(ev inputEvent) {
	before := string(p.query.text)
	if ev.pasted {
		text := strings.Map(func(r rune) rune {
			if unicode.IsPrint(r) {
				return r
			}
			return -1
		}, ev.line)
		p.query.insertAtSelection([]rune(text), nil)
	} else {
		p.query.edit(ev.key)
	}
	if string(p.query.text) != before {
		p.selected, p.first, p.detail = 0, 0, false
	}
}

func (p *usagePanel) input(ev inputEvent) (close, refresh bool) {
	if ev.pasted {
		p.editQuery(ev)
		return false, false
	}
	switch ev.key {
	case 4:
		if len(p.query.text) == 0 {
			return true, false
		}
		p.editQuery(ev)
	case 3:
		if len(p.query.text) == 0 {
			return true, false
		}
		if p.report.Codex != nil {
			p.query, p.first = composer{}, 0
			return false, false
		}
		// Keep the same model selected when the filter is cleared.
		report := p.report.ForPeriod(usagePeriods[p.index])
		filtered := p.models(report)
		index := p.selected
		p.query, p.selected, p.first = composer{}, 0, 0
		if index >= 0 && index < len(filtered) {
			target := filtered[index]
			for i, row := range p.models(report) {
				if row.Model == target.Model {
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
		if len(p.query.text) != 0 && (ev.key == left || ev.key == right) {
			p.editQuery(ev)
			return false, false
		}
		if p.detail || p.report.Source == "grok" {
			return false, false
		}
		delta := 1
		if ev.key == left || ev.key == backTab {
			delta = -1
		}
		p.index = (p.index + delta + len(usagePeriods)) % len(usagePeriods)
		p.selected, p.first = 0, 0
	case down, selectDown, pageDown, selectPageDown:
		if p.report.Codex != nil {
			p.first++
		} else {
			p.selected++
		}
	case up, selectUp, pageUp, selectPageUp:
		if p.report.Codex != nil {
			p.first = max(0, p.first-1)
		} else {
			p.selected = max(0, p.selected-1)
		}
	case '\r', '\n':
		p.detail = p.report.Codex == nil && len(p.models(p.report.ForPeriod(usagePeriods[p.index]))) > 0
	default:
		p.editQuery(ev)
	}
	return false, false
}
func (p *usagePanel) rows(width, height int) ([]string, int, int) {
	p.highlight = -1
	period := usagePeriods[p.index]
	r := p.report.ForPeriod(period)
	if p.reply != nil {
		r.Status = "fetching"
	}
	if !usageHasData(r) {
		return p.usageMessage(r, width, height, time.Now())
	}
	if r.Source == "grok" {
		return p.grokRows(width, height, time.Now())
	}
	if r.Source == "chatgpt" {
		return p.codexRows(width, height, time.Now())
	}
	return p.gatewayRows(r, width, height, time.Now())
}

func (p *usagePanel) paint(lines []string, color bool, palette syntax.Palette) {
	if p.highlight > 0 && p.highlight < len(lines)-1 {
		line := lines[p.highlight]
		if color {
			lines[p.highlight] = palette.Paint("selected_completion", line)
		}
		if lines[p.highlight] == line && strings.HasPrefix(line, "  ") {
			lines[p.highlight] = "> " + line[2:]
		}
	}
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
func (t *Terminal) drawUsage(p *usagePanel) {
	w, h, err := t.size()
	if err != nil || w < 2 || h < 4 {
		w, h = 80, 24
	}
	lines, row, col := p.rows(w, h)
	color := t.colorEnabled()
	p.paint(lines, color, t.currentPalette(color))
	t.drawPanelAt(lines, row, col, w, h)
}
