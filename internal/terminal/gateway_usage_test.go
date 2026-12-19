package terminal

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/rivo/uniseg"
	"gx/internal/gateway"
	"gx/internal/syntax"
)

func TestGatewayUsageColumns(t *testing.T) {
	p := usagePanel{index: 2}
	long := "google/test-model-with-a-long-id-for-width"
	models := []gateway.ModelUsage{{Model: long, Totals: gateway.UsageTotals{Requests: 49923, Spend: 6576.24, Total: 6900000}}}
	r := gateway.UsageReport{Period: "month", Models: models, Totals: models[0].Totals}
	for _, w := range []int{40, 72, 80, 100, 240} {
		lines := p.gatewayTable(r, models, w, 20)
		if len(lines) != 2 || uniseg.StringWidth(lines[1]) > w || !strings.Contains(lines[1], "$6,576.24") || !strings.Contains(lines[1], "49,923") {
			t.Fatal(w, lines)
		}
		if strings.Contains(lines[0], "share") != (w >= 81) || strings.Contains(lines[0], "tokens") != (w >= 73) || strings.Contains(lines[1], long) != (w >= 65) {
			t.Fatal(w, lines)
		}
		if strings.Contains(lines[0], "tokens") && !strings.HasSuffix(lines[1], "6.9M") {
			t.Fatal(lines)
		}
	}
	for _, w := range []int{40, 47, 55, 80} {
		rows := usageBudget(&gateway.UsageBudget{Spent: 21, Limit: 100, Period: "monthly"}, w, time.Date(2026, 10, 31, 23, 0, 0, 0, time.UTC))
		if strings.Contains(rows[1], "size") != (w >= 47) || strings.Contains(rows[2], "nov 1") != (w >= 55) || !strings.Contains(rows[2], "21%") {
			t.Fatal(rows)
		}
	}
}

func TestGatewayUsageScrollTotals(t *testing.T) {
	p := usagePanel{index: 2}
	for i := 0; i < 25; i++ {
		p.report.Models = append(p.report.Models, gateway.ModelUsage{Model: fmt.Sprintf("provider/m%02d", i), Totals: gateway.UsageTotals{Spend: float64(100 - i), Requests: 1, Input: 100}})
	}
	p.report.Totals = gateway.SumUsage(p.report.Models)
	p.report.Status = "ready"
	lines, _, _ := p.rows(81, 40)
	view := strings.Join(lines, "\n")
	if !strings.Contains(view, "provider/m09") || strings.Contains(view, "provider/m10") || !strings.Contains(view, "15 more") || !strings.Contains(view, "$1,245.00") {
		t.Fatal(view)
	}
	p.paint(lines, false, syntax.Palette{})
	if !strings.HasPrefix(lines[p.highlight], "> provider/m00") {
		t.Fatal(lines)
	}
	p.selected = 24
	lines, _, _ = p.rows(81, 40)
	if !strings.HasPrefix(lines[p.highlight], "  provider/m24") || strings.Contains(strings.Join(lines, "\n"), "more") {
		t.Fatal(lines)
	}
}

func TestGatewayUsageDetail(t *testing.T) {
	r := gateway.UsageReport{Period: "month", Totals: gateway.UsageTotals{Spend: 20}, Models: []gateway.ModelUsage{{Model: "sample", Totals: gateway.UsageTotals{Spend: 9.8, Input: 5000, Requests: 100}}}}
	for _, w := range []int{40, 50, 80} {
		lines := gatewayDetail(r, "sample", w)
		if len(lines) != 15 || strings.Contains(lines[2], "$") || !strings.Contains(lines[4], "$9.80") || !strings.Contains(lines[4], "49.0%") || !strings.Contains(lines[9], "5.0K") {
			t.Fatal(lines)
		}
		if strings.Contains(lines[6], "cache write") != (w >= 62) || strings.Contains(lines[6], "cache wr") != (w >= 48) {
			t.Fatal(w, lines)
		}
		for _, line := range lines {
			if uniseg.StringWidth(line) > w {
				t.Fatal(line)
			}
		}
	}
	hit, latency, speed, errs := usagePerf(gateway.UsagePerformance{Requests: 10, Hit: 954, Errors: 4, TTFTRequests: 2, TTFT: 4200, TPSRequests: 1, TPS: 75})
	if hit != "95.4%" || latency != "2.1s" || speed != "75" || errs != "0.4%" {
		t.Fatal(hit, latency, speed, errs)
	}
}
