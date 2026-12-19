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

func usageAge(d time.Duration) string {
	switch {
	case d < time.Minute:
		return "just now"
	case d < time.Hour:
		return fmt.Sprintf("%dm ago", d/time.Minute)
	case d < 24*time.Hour:
		return fmt.Sprintf("%dh ago", d/time.Hour)
	default:
		return fmt.Sprintf("%dd ago", d/(24*time.Hour))
	}
}

func usageReset(d time.Duration) string {
	if d <= 0 {
		return "now"
	}
	m := 1 + (d-1)/time.Minute
	switch {
	case m < 60:
		return fmt.Sprintf("in %dm", m)
	case m < 1440:
		return fmt.Sprintf("in %dh %dm", m/60, m%60)
	default:
		return fmt.Sprintf("in %dd %dh", m/1440, m%1440/60)
	}
}

func grokAmount(cents int64) string {
	cents = max(0, cents)
	dollars := strconv.FormatInt(cents/100, 10)
	for i := len(dollars) - 3; i > 0; i -= 3 {
		dollars = dollars[:i] + "," + dollars[i:]
	}
	return fmt.Sprintf("$%s.%02d", dollars, cents%100)
}

func usageCell(s string, width int) string {
	s = clipPanelText(s, width)
	return s + strings.Repeat(" ", max(0, width-uniseg.StringWidth(s)))
}

func grokPlan(u *gateway.GrokUsage, width int) []string {
	plan, credits, pay := "-", "-", "off"
	if u.Settings != nil && u.Settings.Plan != nil {
		plan = gateway.SafeLine(*u.Settings.Plan)
	}
	if u.Prepaid != nil {
		credits = "none"
		if *u.Prepaid > 0 {
			credits = grokAmount(*u.Prepaid)
		}
	}
	if u.Cap != nil && *u.Cap > 0 && (u.Settings == nil || u.Settings.OnDemand == nil || *u.Settings.OnDemand) {
		var used int64
		if u.Paid != nil {
			used = *u.Paid
		}
		pay = grokAmount(used) + " of " + grokAmount(*u.Cap)
	}
	n := min(24, max(10, uniseg.StringWidth(plan)+2))
	head := usageCell("plan", n)
	data := usageCell(clipPanelText(plan, n-1), n)
	if width >= n+11 {
		head += fmt.Sprintf("%11s", "credits")
		data += fmt.Sprintf("%11s", credits)
		if width >= n+14+max(len("pay as you go"), len(pay)) {
			head += "   pay as you go"
			data += "   " + pay
		}
	}
	return []string{head, data}
}

func grokHeader(r gateway.UsageReport, title string, width int, now time.Time) string {
	status := r.GrokFailure()
	if r.Status == "fetching" {
		status = "fetching…"
	} else if r.Fetched != nil {
		if status != "" {
			status += ", last "
		}
		status += "updated " + usageAge(now.Sub(time.UnixMilli(*r.Fetched)))
	}
	label := "grok (xAI)"
	if status != "" {
		label += " · " + status
	}
	if len(title)+2+uniseg.StringWidth(label) > width {
		label = status
	}
	if label == "" {
		return title
	}
	return title + strings.Repeat(" ", max(2, width-len(title)-uniseg.StringWidth(label))) + label
}

func grokLimit(u *gateway.GrokUsage, now time.Time) []string {
	window, reset := "-", "-"
	if u.Period != nil {
		switch *u.Period {
		case "weekly":
			window = "7d"
		case "monthly":
			window = "month"
		}
	}
	if u.Reset != nil {
		reset = usageReset(time.UnixMilli(*u.Reset).Sub(now))
	}
	return []string{"limit  window   used  resets", fmt.Sprintf("grok   %6s%6.0f%%  %s", window, math.Floor(*u.Used), reset)}
}

func grokProducts(u *gateway.GrokUsage, text []rune) ([]string, int) {
	query := []rune(strings.ToLower(string(text)))
	n := len("product")
	for _, m := range u.Products {
		n = max(n, uniseg.StringWidth(gateway.SafeLine(m.Name)))
	}
	n = min(24, n)
	products := []string{usageCell("product", n) + "     used"}
	for _, m := range u.Products {
		if usageMatch(m.Name, query) {
			products = append(products, fmt.Sprintf("%s%8.1f%%", usageCell(gateway.SafeLine(m.Name), n), m.Used))
		}
	}
	count := len(products) - 1
	if len(products) == 1 {
		products = append(products, "  No matching products")
	}
	return products, count
}

// Grok reports one billing window. Filter the product table independently
// of the allowance and plan, which stay visible on short terminals.
func (p *usagePanel) grokRows(width, height int, now time.Time) ([]string, int, int) {
	width = max(1, width-1)
	available := max(1, height-3)
	if len(p.query.text) > 0 {
		available = max(1, available-1)
	}
	r := p.report
	title := "Usage"
	var body, products, plan []string
	if u := r.Grok; u != nil {
		plan = grokPlan(u, width)
		switch {
		case u.Settings != nil && u.Settings.URL != nil:
			body = []string{"  usage is managed by your team: " + gateway.SafeLine(*u.Settings.URL)}
		case u.Used == nil && len(u.Products) == 0 && u.Prepaid == nil && u.Paid == nil && u.Cap == nil:
			body = []string{"  no billing data for this plan"}
		default:
			if u.Used != nil {
				body = grokLimit(u, now)
			}
			if len(u.Products) > 0 {
				var count int
				products, count = grokProducts(u, p.query.text)
				title += fmt.Sprintf(" %d", count)
			}
		}
	} else if r.Status == "fetching" {
		body = []string{"  fetching usage from Grok"}
	}
	lines := []string{grokHeader(r, title, width, now)}
	for _, section := range [][]string{body, products} {
		if len(section) > 0 && len(lines)+len(section)+len(plan) <= available {
			if len(lines)+len(section)+len(plan)+2 <= available {
				lines = append(lines, "")
			}
			lines = append(lines, section...)
		}
	}
	if len(plan) > 0 {
		if len(lines)+len(plan) < available {
			lines = append(lines, "")
		}
		lines = append(lines, plan...)
	}
	lines = lines[:min(available, len(lines))]
	row, col := 0, 0
	if len(p.query.text) > 0 {
		text, back := p.query.viewport(max(0, width-2))
		row, col = len(lines), min(width, 2+uniseg.StringWidth(text)-back)
		lines = append(lines, "┃ "+text)
	}
	lines = append(lines, "ctrl+r refresh     esc close")
	clipPanelLines(lines, width)
	return lines, row, col
}
