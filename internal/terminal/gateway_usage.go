package terminal

import (
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/rivo/uniseg"
	"gx/internal/gateway"
)

// A column is either present in every row or absent from the whole table.
type usageColumns []int

func (c usageColumns) row(width int, values ...string) string {
	var b strings.Builder
	for i, n := range c {
		if n > width {
			break
		}
		width -= n
		v := clipPanelText(values[i], n)
		if i == 0 {
			b.WriteString(usageCell(v, n))
			continue
		}
		b.WriteString(strings.Repeat(" ", n-uniseg.StringWidth(v)))
		b.WriteString(v)
	}
	return b.String()
}

func usageMoney(value float64) string {
	if value < 1 {
		return fmt.Sprintf("$%.4f", value)
	}
	if value >= float64(math.MaxInt64)/100 {
		return fmt.Sprintf("$%.2g", value)
	}
	return grokAmount(int64(math.Round(value * 100)))
}

func usageCompact(value uint64) string {
	scale := uint64(1_000_000_000_000)
	for _, suffix := range "TBMK" {
		if value >= scale {
			v := float64(value) / float64(scale)
			if v < 10 {
				return fmt.Sprintf("%.1f%c", v, suffix)
			}
			return fmt.Sprintf("%.0f%c", v, suffix)
		}
		scale /= 1000
	}
	return strconv.FormatUint(value, 10)
}

func usageRequests(value uint64) string {
	s := strconv.FormatUint(value, 10)
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	return s
}

func usageNumbers(t *gateway.UsageTotals, total float64) (spent, share, requests, tokens string) {
	if t == nil {
		return "-", "-", "-", "-"
	}
	share = "-"
	if total > 0 {
		share = fmt.Sprintf("%.1f%%", 100*t.Spend/total)
	}
	return usageMoney(t.Spend), share, usageRequests(t.Requests), usageCompact(t.Total)
}

func usageBudget(b *gateway.UsageBudget, width int, now time.Time) []string {
	cols := usageColumns{6, 11, 12, 6}
	head := []string{"budget", "used", "avail", "use%"}
	pct := 0.0
	if b.Limit > 0 {
		pct = min(999, math.Round(b.Spent*100/b.Limit))
	}
	data := []string{"user", usageMoney(b.Spent), usageMoney(max(0, b.Limit-b.Spent)), fmt.Sprintf("%.0f%%", pct)}
	if width >= 47 {
		cols = usageColumns{6, 12, 11, 12, 6}
		head = append([]string{"budget", "size"}, head[1:]...)
		data = append([]string{"user", usageMoney(b.Limit)}, data[1:]...)
	}
	a, v := cols.row(width, head...), cols.row(width, data...)
	if width >= 55 {
		reset := "-"
		today := now.UTC()
		switch b.Period {
		case "daily":
			reset = today.AddDate(0, 0, 1).Format("Jan 2")
		case "monthly":
			reset = time.Date(today.Year(), today.Month()+1, 1, 0, 0, 0, 0, time.UTC).Format("Jan 2")
		}
		a += "  resets"
		v += "  " + strings.ToLower(reset)
	}
	return []string{"", a, v}
}

func gatewayPeriods(r gateway.UsageReport, width int) []string {
	cols := usageColumns{8, 11, 10, 8}
	lines := []string{"", cols.row(width, "period", "spent", "requests", "tokens")}
	for _, name := range usagePeriods {
		var totals *gateway.UsageTotals
		if r.HasRows(name) {
			v := r.ForPeriod(name).Totals
			totals = &v
		}
		cost, _, count, tokens := usageNumbers(totals, 0)
		lines = append(lines, cols.row(width, name, cost, count, tokens))
	}
	return lines
}

func usagePerf(v gateway.UsagePerformance) (hit, ttft, tps, errors string) {
	hit, ttft, tps, errors = "-", "-", "-", "-"
	if v.Requests > 0 {
		hit = fmt.Sprintf("%.1f%%", min(100, v.Hit/float64(v.Requests)))
		errors = fmt.Sprintf("%.1f%%", min(100, v.Errors/float64(v.Requests)))
	}
	if v.TTFTRequests > 0 {
		ms := v.TTFT / float64(v.TTFTRequests)
		ttft = fmt.Sprintf("%.0fms", ms)
		if ms >= 1000 {
			ttft = fmt.Sprintf("%.1fs", ms/1000)
		}
	}
	if v.TPSRequests > 0 {
		tps = fmt.Sprintf("%.0f", v.TPS/float64(v.TPSRequests))
	}
	return
}

func gatewayDetail(r gateway.UsageReport, model string, width int) []string {
	periods := usageColumns{8, 11, 8, 10, 8}
	tokens := usageColumns{8, 9, 9, 11, 12, 13}
	labels := []string{"tokens", "input", "output", "reasoning", "cache read", "cache write"}
	if width < 62 {
		tokens = usageColumns{6, 7, 7, 8, 10, 10}
		labels = []string{"tokens", "in", "out", "reason", "cache rd", "cache wr"}
	}
	perf := usageColumns{8, 11, 10, 11, 8}
	rate := "p90 tok/s"
	if width < 48 {
		perf = usageColumns{5, 10, 9, 7, 7}
		rate = "tok/s"
	}
	spentRows := []string{"", periods.row(width, "period", "spent", "share", "requests", "tokens")}
	tokenRows := []string{"", tokens.row(width, labels...)}
	perfRows := []string{"", perf.row(width, "perf", "cache hit", "p90 ttft", rate, "errors")}
	for _, period := range usagePeriods {
		span := r.ForPeriod(period)
		var t *gateway.UsageTotals
		if r.HasRows(period) || period == r.Period {
			for i := range span.Models {
				if span.Models[i].Model == model {
					t = &span.Models[i].Totals
					break
				}
			}
		}
		cost, share, count, total := usageNumbers(t, span.Totals.Spend)
		spentRows = append(spentRows, periods.row(width, period, cost, share, count, total))
		values := []string{period, "-", "-", "-", "-", "-"}
		if t != nil {
			for i, v := range []uint64{t.Input, t.Output, t.Reasoning, t.Read, t.Write} {
				values[i+1] = usageCompact(v)
			}
		}
		tokenRows = append(tokenRows, tokens.row(width, values...))
		hit, latency, speed, errors := usagePerf(r.Performance(period, model))
		perfRows = append(perfRows, perf.row(width, period, hit, latency, speed, errors))
	}
	return append(append(spentRows, tokenRows...), perfRows...)
}

func usageModelName(name string, width int) string {
	name = gateway.SafeLine(name)
	if uniseg.StringWidth(name) <= width {
		return name
	}
	prefix := clipPanelText(name, width/2)
	room := width - uniseg.StringWidth(prefix) - 1
	var ends []int
	clusters := uniseg.NewGraphemes(name)
	for clusters.Next() {
		start, _ := clusters.Positions()
		ends = append(ends, start)
	}
	suffix := len(name)
	for i := len(ends) - 1; i >= 0; i-- {
		w := uniseg.StringWidth(name[ends[i]:suffix])
		if w > room {
			break
		}
		room -= w
		suffix = ends[i]
	}
	return prefix + "…" + name[suffix:]
}

// Measure all names before filtering so a search does not move the numbers.
func (p *usagePanel) gatewayTable(r gateway.UsageReport, rows []gateway.ModelUsage, width, height int) []string {
	if len(rows) == 0 {
		empty := [...]string{"no usage today (UTC)", "no usage in the last 7 days", "no usage this month"}[p.index]
		if len(r.Models) > 0 {
			empty = "No matching models"
		} else if !r.HasRows(r.Period) {
			period := [...]string{"today's", "7d", "month"}[p.index]
			if r.Status == "fetching" {
				empty = "fetching " + period + " usage…"
			} else if r.Status == "failed" {
				empty = period + " usage unavailable"
			}
		}
		return []string{"  " + empty}
	}
	n := 5
	if len(r.Models) > min(10, height-1) {
		n = len(fmt.Sprintf("%d more", len(r.Models)))
	}
	for _, m := range r.Models {
		n = max(n, uniseg.StringWidth(gateway.SafeLine(m.Model)))
	}
	share := n+39 <= width
	tokens := n+31 <= width
	n = min(n, max(8, width-23))
	format := func(name string, t *gateway.UsageTotals) string {
		cost, pct, count, total := "spent", "share", "requests", "tokens"
		if t != nil {
			cost, pct, count, total = usageNumbers(t, r.Totals.Spend)
		}
		cols := usageColumns{n, 11}
		values := []string{usageModelName(name, n), cost}
		if share {
			cols = append(cols, 8)
			values = append(values, pct)
		}
		cols = append(cols, 10)
		values = append(values, count)
		if tokens {
			cols = append(cols, 8)
			values = append(values, total)
		}
		return "  " + cols.row(width-2, values...)
	}
	lines := []string{format("model", nil)}
	count := max(1, min(10, height-1, len(rows)))
	if count < len(rows) && count == height-1 && count > 1 {
		count--
	}
	p.first = min(len(rows)-count, min(p.selected, max(p.first, p.selected-count+1)))
	end := p.first + count
	for _, m := range rows[p.first:end] {
		lines = append(lines, format(m.Model, &m.Totals))
	}
	if end < len(rows) && len(lines) < height {
		sum := gateway.SumUsage(rows[end:])
		lines = append(lines, format(fmt.Sprintf("%d more", len(rows)-end), &sum))
	}
	return lines
}

func (p *usagePanel) gatewayRows(r gateway.UsageReport, width, height int, now time.Time) ([]string, int, int) {
	width = max(1, width-1)
	rows := p.models(r)
	p.selected = max(0, min(p.selected, len(rows)-1))
	tabs := usagePeriods
	tabs[p.index] = "[" + r.Period + "]"
	status := ""
	if p.reply != nil || r.Status == "fetching" {
		status = "fetching…"
	} else if r.Fetched != nil {
		status = "updated " + usageAge(now.Sub(time.UnixMilli(*r.Fetched)))
	}
	title := fmt.Sprintf("Usage %d  %s", len(rows), strings.Join(tabs[:], "  "))
	if len(title)+uniseg.StringWidth(status)+2 > width {
		title = fmt.Sprintf("Usage %d  [%s]", len(rows), r.Period)
	}
	header := usageHeading(title, gateway.SafeLine(r.Label), status, width)
	lines := []string{header}
	help := "↑↓ navigate     tab period     enter detail     ctrl+r refresh     esc close"
	if width < 75 {
		help = "↑↓ move  tab period  enter detail  ctrl+r  esc"
	}
	available := max(1, height-3)
	if len(p.query.text) > 0 {
		available = max(1, available-1)
	}
	if p.detail && len(rows) > 0 {
		model := rows[p.selected].Model
		lines[0] = usageHeading("", fmt.Sprintf("%s, model %d of %d", gateway.SafeLine(model), p.selected+1, len(rows)), status, width)
		lines = append(lines, gatewayDetail(r, model, width)...)
		help = "↑↓ navigate     ctrl+r refresh     esc back"
	} else {
		if r.Reason != nil {
			parts := strings.SplitN(r.Text(), "\n", 3)
			if len(parts) > 1 {
				lines = append(lines, parts[1])
			}
		}
		if r.Status != "unavailable" && r.Status != "" {
			summary := gatewayPeriods(r, width)
			if len(lines)+len(summary)+3 <= available {
				lines = append(lines, summary...)
			}
			if r.Budget != nil && len(lines)+6 <= available {
				lines = append(lines, usageBudget(r.Budget, width, now)...)
			}
			if available-len(lines) > 2 {
				lines = append(lines, "")
			}
			tableStart := len(lines) + 1
			table := p.gatewayTable(r, rows, width, available-len(lines))
			lines = append(lines, table...)
			if len(rows) > 0 {
				p.highlight = tableStart + p.selected - p.first
			}
		}
	}
	lines = lines[:min(len(lines), available)]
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
